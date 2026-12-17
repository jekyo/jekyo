package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/jekyo/jekyo/internal/contexts"
	"github.com/jekyo/jekyo/internal/provision"
	"github.com/jekyo/jekyo/internal/sshx"
)

func newServerCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "server",
		Short: "Install, inspect, and uninstall JEKYO servers",
	}
	cmd.AddCommand(
		newServerPreflightCmd(),
		newServerInstallCmd(),
		newServerUpgradeCmd(),
		newServerUninstallCmd(),
		newServerInfoCmd(),
		newServerHardenCmd(),
	)
	return cmd
}

var sshKeyFlag string

func dial(target string) (*sshx.Client, error) {
	return sshx.Dial(target, sshx.Options{KeyPath: sshKeyFlag})
}

func printPreflight(cmd *cobra.Command, results []provision.CheckResult) {
	w := tabwriter.NewWriter(cmd.OutOrStdout(), 2, 4, 2, ' ', 0)
	for _, r := range results {
		note := ""
		if r.Fixable {
			note = " (fixable with --fix)"
		}
		fmt.Fprintf(w, "%s\t%s\t%s%s\n", r.Status, r.Name, r.Detail, note)
	}
	w.Flush()
}

func newServerPreflightCmd() *cobra.Command {
	var storage string
	var fix bool
	cmd := &cobra.Command{
		Use:   "preflight <user@host>",
		Short: "Check a server, optionally remediating what --fix can",
		Long: "Check a server. Without --fix nothing on the server changes.\n\n" +
			"With --fix, apply the remediations the report marks fixable and re-check.\n" +
			"This touches only what those fixes touch — unlike `server install --fix`,\n" +
			"no k3s convergence follows, so it is safe on a server running workloads.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ssh, err := dial(args[0])
			if err != nil {
				return err
			}
			defer ssh.Close()
			in := &provision.Installer{SSH: ssh, Cfg: provision.Config{StoragePath: storage}, Out: cmd.OutOrStdout()}
			facts, err := in.GatherFacts()
			if err != nil {
				return err
			}
			results := provision.Preflight(facts, in.Cfg)
			printPreflight(cmd, results)
			// Fix before the Blocking check: a FAIL may itself be fixable.
			if fix {
				fixable := provision.Fixables(results)
				if len(fixable) == 0 {
					cmd.Println("\nNothing to fix.")
				} else {
					if err := in.ApplyFixes(results); err != nil {
						return err
					}
					if facts, err = in.GatherFacts(); err != nil {
						return err
					}
					results = provision.Preflight(facts, in.Cfg)
					cmd.Println()
					printPreflight(cmd, results)
				}
			}
			if provision.Blocking(results) {
				return fmt.Errorf("preflight has failures")
			}
			cmd.Println("\nServer is installable.")
			return nil
		},
	}
	cmd.Flags().StringVar(&storage, "storage", "/storage", "planned storage path (for the disk-space check)")
	cmd.Flags().BoolVar(&fix, "fix", false, "apply the fixable remediations, then re-check (no k3s convergence)")
	return cmd
}

func newServerInstallCmd() *cobra.Command {
	var cfg provision.Config
	var name string
	var purgeDockerData bool
	cmd := &cobra.Command{
		Use:   "install <user@host>",
		Short: "Turn an Ubuntu server into a JEKYO cluster (idempotent)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target := args[0]
			if cfg.IP == "" {
				return fmt.Errorf("--ip is required (the public IP the cluster advertises)")
			}
			if cfg.Domain != "" && cfg.AcmeEmail == "" {
				return fmt.Errorf("--acme-email is required with --domain (Let's Encrypt registration)")
			}
			if name == "" {
				name = strings.ReplaceAll(cfg.IP, ".", "-")
			}
			store, err := contexts.Open()
			if err != nil {
				return err
			}

			ssh, err := dial(target)
			if err != nil {
				return err
			}
			defer ssh.Close()
			in := &provision.Installer{SSH: ssh, Cfg: cfg, Out: cmd.OutOrStdout()}

			facts, err := in.GatherFacts()
			if err != nil {
				return err
			}
			if cfg.RemoveDocker && facts.Docker != nil {
				if purgeDockerData {
					if !confirm(cmd, fmt.Sprintf("Also DELETE /var/lib/docker on %s (images and volumes, unrecoverable)?", target)) {
						purgeDockerData = false
					}
				}
				if err := in.RemoveDocker(purgeDockerData); err != nil {
					return err
				}
				if facts, err = in.GatherFacts(); err != nil {
					return err
				}
			}
			results := provision.Preflight(facts, cfg)
			printPreflight(cmd, results)
			if cfg.Fix && len(provision.Fixables(results)) > 0 {
				if err := in.ApplyFixes(results); err != nil {
					return err
				}
				if facts, err = in.GatherFacts(); err != nil {
					return err
				}
				results = provision.Preflight(facts, cfg)
			}
			if provision.Blocking(results) {
				return fmt.Errorf("preflight failed: fix the FAIL items above and re-run")
			}

			// Reuse credentials on converge so re-installs don't rotate secrets.
			creds := provision.Credentials{RegistryUser: "jekyo"}
			var prevLogins map[string]contexts.Login
			if prev, err := store.Get(name); err == nil {
				if prev.Registry != nil {
					creds.RegistryUser = prev.Registry.Username
					creds.RegistryPassword = prev.Registry.Password
				}
				if prev.VPN != nil {
					creds.VPNPassword = prev.VPN.Password
				}
				prevLogins = prev.Logins
			}
			// the server's own copy wins: converging from another machine
			// (or a stale context) must not rotate secrets others still use
			sc := readServerCreds(ssh)
			if sc.RegistryPassword != "" {
				creds.RegistryUser, creds.RegistryPassword = sc.RegistryUser, sc.RegistryPassword
			}
			if sc.VPNPassword != "" {
				creds.VPNPassword = sc.VPNPassword
			}
			if creds.RegistryPassword == "" {
				if creds.RegistryPassword, err = provision.NewPassword(); err != nil {
					return err
				}
			}
			if creds.VPNPassword == "" {
				if creds.VPNPassword, err = provision.NewPassword(); err != nil {
					return err
				}
			}

			if err := in.Install(facts, creds); err != nil {
				return err
			}

			kubeconfig, err := in.FetchKubeconfig()
			if err != nil {
				return err
			}
			meta := contexts.Meta{
				Name:      name,
				SSH:       target,
				IP:        cfg.IP,
				Domain:    cfg.Domain,
				Storage:   cfg.StoragePath,
				Arch:      facts.Arch,
				CreatedAt: time.Now(),
				Registry:  &contexts.Registry{Username: creds.RegistryUser, Password: creds.RegistryPassword},
				Logins:    prevLogins,
			}
			if cfg.Domain != "" {
				meta.Registry.Host = "registry." + cfg.Domain
			}
			if !cfg.NoVPN {
				meta.VPN = &contexts.VPN{Password: creds.VPNPassword}
				if cfg.Domain != "" {
					meta.VPN.AdminURL = "https://vpn." + cfg.Domain
				}
			}
			if err := store.Save(meta); err != nil {
				return err
			}
			if err := os.WriteFile(store.KubeconfigPath(name), kubeconfig, 0o600); err != nil {
				return err
			}
			if err := store.SetCurrent(name); err != nil {
				return err
			}
			if err := syncCreds(store, &meta); err != nil {
				cmd.PrintErrf("warning: storing credentials on the server: %v ('jekyo context add' elsewhere will lack the VPN password)\n", err)
			}

			cmd.Println("\nCluster ready. Context:", name, "(now current)")
			cmd.Println("  kubectl:  jekyo kubectl -- get pods -A")
			if meta.Registry.Host != "" {
				cmd.Printf("  registry: https://%s (user %s, password: 'jekyo context show --show-secrets')\n", meta.Registry.Host, creds.RegistryUser)
			}
			if meta.VPN != nil {
				cmd.Printf("  vpn:      admin UI %s (password: 'jekyo context show --show-secrets')\n", orDash(meta.VPN.AdminURL))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&cfg.IP, "ip", "", "public IP of the server (required)")
	cmd.Flags().StringVar(&cfg.StoragePath, "storage", "/storage", "persisted local volume path")
	cmd.Flags().StringVar(&cfg.Domain, "domain", "", "base domain (enables TLS certs, registry.<domain>, vpn.<domain>)")
	cmd.Flags().StringVar(&cfg.InternalDomain, "internal-domain", "cluster.local", "cluster-internal DNS suffix (e.g. jekyo.internal); affects only in-cluster/VPN names")
	cmd.Flags().StringVar(&cfg.AcmeEmail, "acme-email", "", "Let's Encrypt account email (required with --domain)")
	cmd.Flags().StringVar(&name, "name", "", "context name (default: derived from --ip)")
	cmd.Flags().StringVar(&cfg.K3sVersion, "k3s-version", "", "k3s version for a new server (default "+provision.DefaultK3sVersion+"); an existing one keeps its version, see 'server upgrade'")
	cmd.Flags().IntVar(&cfg.PidsLimit, "pids-limit", 0, "max processes per pod, cluster-wide (default: kubelet's); pass it again on every re-install")
	cmd.Flags().BoolVar(&cfg.NoVPN, "no-vpn", false, "skip the WireGuard VPN addon")
	cmd.Flags().BoolVar(&cfg.NoGPU, "no-gpu", false, "skip NVIDIA setup even if a GPU is present")
	cmd.Flags().BoolVar(&cfg.Fix, "fix", false, "auto-remediate fixable preflight warnings")
	cmd.Flags().BoolVar(&cfg.RemoveDocker, "remove-docker", false, "purge a detected Docker engine before installing")
	cmd.Flags().BoolVar(&purgeDockerData, "purge-docker-data", false, "with --remove-docker: also delete /var/lib/docker (asks confirmation)")
	return cmd
}

// newServerUpgradeCmd moves k3s to the newest release jekyo has been
// tested through, one Kubernetes minor at a time.
func newServerUpgradeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "upgrade",
		Short: "Upgrade Kubernetes (k3s) on the current context's server",
		Long: `Upgrades k3s one Kubernetes minor version at a time up to ` + provision.DefaultK3sVersion + `.

Each step downloads and verifies k3s, copies the datastore, swaps the binary
and checks the server; if a step fails, the previous version and datastore
are restored and the upgrade stops there. App containers keep running, but
deploys and restarts wait while k3s itself restarts.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			m, ssh, err := contextSSH()
			if err != nil {
				return err
			}
			defer ssh.Close()
			in := &provision.Installer{SSH: ssh, Out: cmd.OutOrStdout()}
			facts, err := in.GatherFacts()
			if err != nil {
				return err
			}
			if facts.K3sVersion == "" {
				return fmt.Errorf("no k3s on %s", m.SSH)
			}
			path, err := provision.UpgradePath(facts.K3sVersion)
			if err != nil {
				return err
			}
			if len(path) == 0 {
				cmd.Printf("%s runs k3s %s; nothing to upgrade.\n", m.Name, facts.K3sVersion)
				return nil
			}
			cmd.Printf("%s runs k3s %s. Steps: %s\n", m.Name, facts.K3sVersion, strings.Join(path, " → "))
			if !confirm(cmd, fmt.Sprintf("Upgrade %s (%s)? Some pods may restart.", m.Name, m.SSH)) {
				return fmt.Errorf("aborted")
			}
			for _, v := range path {
				if err := in.Upgrade(v); err != nil {
					return err
				}
			}
			cmd.Println("Done. Check the apps with: jekyo ls")
			return nil
		},
	}
}

func newServerUninstallCmd() *cobra.Command {
	var purgeStorage bool
	cmd := &cobra.Command{
		Use:   "uninstall <context>",
		Short: "Remove k3s from the server and delete the context",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := contexts.Open()
			if err != nil {
				return err
			}
			m, err := store.Get(args[0])
			if err != nil {
				return err
			}
			if !confirm(cmd, fmt.Sprintf("Uninstall k3s and all apps from %s (%s)?", m.Name, m.SSH)) {
				return fmt.Errorf("aborted")
			}
			if purgeStorage {
				if !confirm(cmd, fmt.Sprintf("Also DELETE all data under %s on the server (unrecoverable)?", m.Storage)) {
					purgeStorage = false
				}
			}
			ssh, err := dial(m.SSH)
			if err != nil {
				return err
			}
			defer ssh.Close()
			in := &provision.Installer{SSH: ssh, Cfg: provision.Config{StoragePath: m.Storage}, Out: cmd.OutOrStdout()}
			if err := in.Uninstall(purgeStorage); err != nil {
				return err
			}
			if err := store.Remove(m.Name); err != nil {
				return err
			}
			cmd.Println("Server clean. Context removed.")
			return nil
		},
	}
	cmd.Flags().BoolVar(&purgeStorage, "purge-storage", false, "also wipe the storage path (asks confirmation)")
	return cmd
}

func newServerInfoCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "info",
		Short: "Show cluster health for the current context",
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := contexts.Open()
			if err != nil {
				return err
			}
			m, err := store.Resolve(contextFlag)
			if err != nil {
				return err
			}
			ssh, err := dial(m.SSH)
			if err != nil {
				return err
			}
			defer ssh.Close()
			out, err := ssh.Run(
				`k3s --version | head -1; ` +
					`k3s kubectl get nodes -o wide --no-headers; ` +
					`echo "---not-running---"; ` +
					`k3s kubectl get pods -A --no-headers --field-selector=status.phase!=Running,status.phase!=Succeeded; ` +
					`echo "---disk---"; df -h ` + m.Storage + ` 2>/dev/null | tail -1; ` +
					`nvidia-smi -L 2>/dev/null; true`)
			if err != nil {
				return err
			}
			cmd.Println(out)
			return nil
		},
	}
	return cmd
}

// confirmScanner is shared across confirm calls: a fresh bufio.Scanner per
// call would read ahead and swallow answers meant for later prompts.
var confirmScanner *bufio.Scanner

func confirm(cmd *cobra.Command, question string) bool {
	fmt.Fprintf(cmd.OutOrStdout(), "%s [y/N]: ", question)
	if confirmScanner == nil {
		confirmScanner = bufio.NewScanner(cmd.InOrStdin())
	}
	if !confirmScanner.Scan() {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(confirmScanner.Text()), "y")
}

// newServerHardenCmd installs the two boring guards every internet-facing
// box should run: fail2ban (bans brute-force SSH sources) and
// unattended-upgrades (applies security updates automatically).
func newServerHardenCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "harden [user@host]",
		Short: "Enable fail2ban and automatic security updates on the server",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target := ""
			if len(args) == 1 {
				target = args[0]
			} else {
				store, err := contexts.Open()
				if err != nil {
					return err
				}
				m, err := store.Resolve(contextFlag)
				if err != nil {
					return err
				}
				target = m.SSH
			}
			ssh, err := dial(target)
			if err != nil {
				return err
			}
			defer ssh.Close()

			step := func(name, remote string) error {
				fmt.Fprintf(cmd.OutOrStdout(), "→ %s ... ", name)
				if _, err := ssh.Run(remote); err != nil {
					fmt.Fprintln(cmd.OutOrStdout(), "FAILED")
					return fmt.Errorf("%s: %w", name, err)
				}
				fmt.Fprintln(cmd.OutOrStdout(), "done")
				return nil
			}
			if err := step("installing fail2ban and unattended-upgrades",
				"DEBIAN_FRONTEND=noninteractive apt-get update -q && DEBIAN_FRONTEND=noninteractive apt-get install -y -q fail2ban unattended-upgrades"); err != nil {
				return err
			}
			if err := step("configuring the sshd jail",
				`printf '[sshd]\nenabled = true\nmaxretry = 5\nbantime = 1h\nfindtime = 10m\n' > /etc/fail2ban/jail.d/jekyo-sshd.local && systemctl enable --now fail2ban && systemctl restart fail2ban`); err != nil {
				return err
			}
			if err := step("enabling automatic security updates",
				`printf 'APT::Periodic::Update-Package-Lists "1";\nAPT::Periodic::Unattended-Upgrade "1";\n' > /etc/apt/apt.conf.d/20auto-upgrades && systemctl enable --now unattended-upgrades`); err != nil {
				return err
			}
			out, _ := ssh.Run("fail2ban-client status sshd 2>/dev/null | tail -3")
			cmd.Println("\nHardened. fail2ban sshd jail:")
			cmd.Println(out)
			cmd.Println("Security updates now apply automatically; reboots for kernel updates stay manual (the ui shows when one is needed).")
			return nil
		},
	}
}
