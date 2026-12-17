package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/jekyo/jekyo/internal/addons"
	"github.com/jekyo/jekyo/internal/compile"
	"github.com/jekyo/jekyo/internal/deploy"
	"github.com/jekyo/jekyo/internal/registry"
	"github.com/jekyo/jekyo/internal/sshx"
)

// clusterImage matches in-cluster references inside a manifest. Matching
// the raw text also covers init containers, sidecars and future fields.
var clusterImage = regexp.MustCompile(regexp.QuoteMeta(addons.RegistryHost) + `/[a-zA-Z0-9._/-]+(?::[a-zA-Z0-9._-]+)?(?:@sha256:[a-f0-9]{64})?`)

// usedImages collects every in-cluster image that is running or that a
// stored release could bring back with `jekyo rollback`.
func usedImages(ctx context.Context, d *deploy.Deployer) (map[string]bool, error) {
	used := map[string]bool{}
	pods, err := d.Client.Typed.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for _, p := range pods.Items {
		for _, c := range append(append([]corev1.Container{}, p.Spec.InitContainers...), p.Spec.Containers...) {
			used[c.Image] = true
		}
	}
	nss, err := d.Client.Typed.CoreV1().Namespaces().List(ctx, metav1.ListOptions{LabelSelector: compile.LabelApp})
	if err != nil {
		return nil, err
	}
	for _, ns := range nss.Items {
		// straight from the app label: a failed lookup must stop the
		// prune, not make an app's images look unused
		revs, err := d.Releases(ctx, ns.Labels[compile.LabelApp])
		if err != nil {
			return nil, err
		}
		for _, r := range revs {
			for _, ref := range clusterImage.FindAllString(string(r.Manifest), -1) {
				used[ref] = true
			}
		}
	}
	return used, nil
}

func newImagesPruneCmd() *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Delete registry images no app runs or can roll back to",
		Long: `Deletes images from the cluster registry that no pod uses and no stored
release (the last 10 of every deployed app) refers to, then frees the disk
space. Images pushed by hand and never deployed count as unused.

The registry refuses pushes and restarts during the cleanup, so do not
deploy at the same time.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			m, ssh, err := contextSSH()
			if err != nil {
				return err
			}
			defer ssh.Close()
			env, cleanup, err := buildEnv(m)
			if err != nil {
				return err
			}
			defer cleanup()
			d, err := newDeployer()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Minute)
			defer cancel()
			used, err := usedImages(ctx, d)
			if err != nil {
				return err
			}

			repos, err := env.Registry.Repositories()
			if err != nil {
				return err
			}
			digests := map[string][]string{}
			total, kept := 0, 0
			for _, repo := range repos {
				names, err := env.Registry.Tags(repo)
				if err != nil {
					return err
				}
				tags := map[string]registry.Manifest{}
				for _, tag := range names {
					man, found, err := env.Registry.Manifest(repo, tag)
					if err != nil {
						return err
					}
					if found {
						tags[tag] = man
					}
				}
				gone, del := registry.Unused(tags, func(tag string) bool {
					return imageUsed(used, repo, tag, tags[tag].Digest)
				})
				kept += len(tags) - len(gone)
				total += len(gone)
				if len(del) > 0 {
					digests[repo] = del
				}
				for _, tag := range gone {
					cmd.Printf("  %s:%s\n", repo, tag)
				}
			}
			if total == 0 {
				cmd.Printf("Nothing to prune; all %d images are in use.\n", kept)
				return nil
			}
			cmd.Printf("%d unused, %d in use.\n", total, kept)
			if dryRun {
				return nil
			}
			if !confirm(cmd, fmt.Sprintf("Delete the %d unused images from %s?", total, m.Name)) {
				return fmt.Errorf("aborted")
			}
			for _, repo := range repos {
				for _, digest := range digests[repo] {
					if err := env.Registry.DeleteManifest(repo, digest); err != nil {
						return err
					}
				}
			}
			cmd.Println("Freeing disk space...")
			freed, err := collectRegistryGarbage(ssh)
			if err != nil {
				return err
			}
			cmd.Printf("Done, %s freed.\n", fmtMem(freed))
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "only list what would be deleted")
	return cmd
}

// imageUsed reports whether a tag is referenced by name or by digest.
func imageUsed(used map[string]bool, repo, tag, digest string) bool {
	base := addons.RegistryHost + "/" + repo
	if used[base+":"+tag] || used[base+"@"+digest] || used[base+":"+tag+"@"+digest] {
		return true
	}
	return tag == "latest" && used[base]
}

// collectRegistryGarbage removes unreferenced layers. The registry must not
// accept pushes meanwhile (a layer uploaded during the sweep would be lost)
// and must restart afterwards, or its cache claims layers that are gone.
func collectRegistryGarbage(ssh *sshx.Client) (freed int64, err error) {
	const kc = "k3s kubectl -n kube-system "
	// it has no readiness probe, so also wait until it answers (401 will do)
	const wait = kc + "rollout status statefulset/registry --timeout=180s && " +
		"for i in $(seq 1 30); do curl -s -o /dev/null http://" + addons.RegistryClusterIP + ":5000/v2/ && exit 0; sleep 1; done; echo 'the registry does not answer'; exit 1"
	env := "REGISTRY_STORAGE_MAINTENANCE_READONLY"
	defer func() {
		if _, uerr := ssh.Run(kc + "set env statefulset/registry " + env + "- && " + wait); uerr != nil && err == nil {
			err = fmt.Errorf("the registry is still read-only; re-run the prune: %w", uerr)
		}
	}()
	if _, err := ssh.Run(kc + `set env statefulset/registry '` + env + `={"enabled":true}' && ` + wait); err != nil {
		return 0, err
	}
	out, err := ssh.Run(kc + `exec registry-0 -- sh -c 'du -sk /var/lib/registry | cut -f1; registry garbage-collect /etc/docker/registry/config.yml >/tmp/gc.log 2>&1 || { tail -5 /tmp/gc.log; exit 1; }; du -sk /var/lib/registry | cut -f1'`)
	if err != nil {
		return 0, err
	}
	var before, after int64
	if _, err := fmt.Sscan(strings.TrimSpace(out), &before, &after); err != nil {
		return 0, fmt.Errorf("unexpected answer from the registry: %q", out)
	}
	return (before - after) * 1024, nil
}
