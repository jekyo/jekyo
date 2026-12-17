package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/jekyo/jekyo/internal/alerts"
	"github.com/jekyo/jekyo/internal/contexts"
	"github.com/jekyo/jekyo/internal/health"
	"github.com/jekyo/jekyo/internal/kube"
	"github.com/jekyo/jekyo/internal/sshx"
)

// The checker lives on the server, outside the cluster it watches.
const (
	alertsBinary     = "/usr/local/lib/jekyo/jekyo"
	alertsConfigPath = "/etc/jekyo/alerts.json"
	alertsStatePath  = "/var/lib/jekyo/alerts-state.json"
	alertsUnit       = "jekyo-alerts"
	k3sKubeconfig    = "/etc/rancher/k3s/k3s.yaml"
)

const alertsService = `[Unit]
Description=JEKYO health alerts

[Service]
Type=oneshot
ExecStart=` + alertsBinary + ` alerts run
TimeoutStartSec=120
`

const alertsTimer = `[Unit]
Description=JEKYO health alerts

[Timer]
OnBootSec=3min
OnUnitActiveSec=5min

[Install]
WantedBy=timers.target
`

func newAlertsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "alerts",
		Short: "Report failed backups, broken apps, expiring certificates and full disks",
		Long: `Sends a webhook message when something on the server needs attention:
overdue backups, pods that cannot run, certificates that failed to renew,
disks over ` + fmt.Sprint(alerts.DiskWarnPct) + `% full, or a cluster that does not answer.

The check runs on the server every five minutes, so it works with your
laptop closed. A problem is reported once two checks in a row see it, again
every 24 hours while it lasts, and once more when it is gone.`,
	}
	cmd.AddCommand(newAlertsCheckCmd(), newAlertsEnableCmd(), newAlertsTestCmd(), newAlertsStatusCmd(), newAlertsDisableCmd(), newAlertsRunCmd())
	return cmd
}

func newAlertsCheckCmd() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "check",
		Short: "List current problems (exits 1 when there are any; disks are checked only on the server)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := newDeployer()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
			defer cancel()
			problems, err := health.Check(ctx, d.Client.Typed, time.Now())
			if err != nil {
				return err
			}
			if output == "json" {
				if problems == nil {
					problems = []health.Problem{}
				}
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				if err := enc.Encode(problems); err != nil {
					return err
				}
			} else {
				for _, p := range problems {
					cmd.Println("-", p.Summary)
				}
			}
			switch n := len(problems); {
			case n == 1:
				return errors.New("1 problem found")
			case n > 1:
				return fmt.Errorf("%d problems found", n)
			}
			if output != "json" {
				cmd.Println("No problems found.")
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "output format: json")
	return cmd
}

func newAlertsEnableCmd() *cobra.Command {
	var webhook string
	cmd := &cobra.Command{
		Use:   "enable --webhook <url>",
		Short: "Install the checker on the server and send alerts to a webhook",
		Long: `Installs this jekyo version on the server with a systemd timer that checks
every five minutes. Slack, Discord and Mattermost webhooks work as they are;
any other URL receives JSON with text, server, firing and resolved.

Run it again to change the webhook or to update the checker.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := alerts.ParseWebhook(webhook); err != nil {
				return err
			}
			m, ssh, err := contextSSH()
			if err != nil {
				return err
			}
			defer ssh.Close()
			server := m.Domain
			if server == "" {
				server = m.Name
			}
			cfg := alerts.Config{Webhook: webhook, Server: server, Disks: []string{"/", "/var/lib/rancher"}}
			if m.Storage != "" {
				cfg.Disks = append(cfg.Disks, m.Storage)
			}
			raw, err := json.MarshalIndent(cfg, "", "  ")
			if err != nil {
				return err
			}

			cmd.Println("Installing the checker on the server...")
			arch, err := ssh.Run("uname -m")
			if err != nil {
				return err
			}
			bin, err := serverBinary(arch)
			if err != nil {
				return err
			}
			// replace by rename: the old one may be running
			if err := ssh.WriteFile(alertsBinary+".new", bin, "0755"); err != nil {
				return err
			}
			for _, f := range []struct {
				path, mode string
				data       []byte
			}{
				{alertsConfigPath, "0600", raw},
				{"/etc/systemd/system/" + alertsUnit + ".service", "0644", []byte(alertsService)},
				{"/etc/systemd/system/" + alertsUnit + ".timer", "0644", []byte(alertsTimer)},
			} {
				if err := ssh.WriteFile(f.path, f.data, f.mode); err != nil {
					return err
				}
			}
			if _, err := ssh.Run(fmt.Sprintf("mv -f %[1]s.new %[1]s && systemctl daemon-reload && %[1]s alerts run --test && systemctl enable --now %[2]s.timer && systemctl start %[2]s.service",
				alertsBinary, alertsUnit)); err != nil {
				return err
			}
			cmd.Println("Alerts are on. A test message was sent to the webhook.")
			return nil
		},
	}
	cmd.Flags().StringVar(&webhook, "webhook", "", "URL that receives the alerts (required)")
	_ = cmd.MarkFlagRequired("webhook")
	return cmd
}

func newAlertsTestCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "test",
		Short: "Send a test message from the server",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, ssh, err := contextSSH()
			if err != nil {
				return err
			}
			defer ssh.Close()
			if _, err := ssh.Run("test -f " + alertsConfigPath); err != nil {
				return errAlertsOff
			}
			if _, err := ssh.Run(alertsBinary + " alerts run --test"); err != nil {
				return err
			}
			cmd.Println("Test message sent.")
			return nil
		},
	}
}

var errAlertsOff = errors.New("alerts are off on this server; turn them on with: jekyo alerts enable --webhook <url>")

func newAlertsStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show whether the server's checker is running and what it last saw",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, ssh, err := contextSSH()
			if err != nil {
				return err
			}
			defer ssh.Close()
			if out, _ := ssh.Run("systemctl is-active " + alertsUnit + ".timer || true"); strings.TrimSpace(out) != "active" {
				return errAlertsOff
			}
			ver, _ := ssh.Run(alertsBinary + " version")
			cmd.Printf("Alerts are on (%s), checking every 5 minutes.\n", strings.TrimSpace(ver))
			if out, _ := ssh.Run("systemctl show -p Result --value " + alertsUnit + ".service"); strings.TrimSpace(out) != "success" {
				log, _ := ssh.Run("journalctl -u " + alertsUnit + ".service -n 5 --no-pager -o cat")
				cmd.Println("The last check FAILED:\n" + log)
			}
			state := alerts.State{}
			if raw, err := ssh.ReadFile(alertsStatePath); err == nil {
				_ = json.Unmarshal(raw, &state)
			}
			if len(state) == 0 {
				cmd.Println("No problems at the last check.")
			}
			for _, e := range state {
				cmd.Printf("- %s (since %s)\n", e.Summary, ago(e.Since))
			}
			return nil
		},
	}
}

func newAlertsDisableCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "disable",
		Short: "Stop alerts and remove the checker from the server",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, ssh, err := contextSSH()
			if err != nil {
				return err
			}
			defer ssh.Close()
			if _, err := ssh.Run(fmt.Sprintf("systemctl disable --now %[1]s.timer 2>/dev/null; rm -f /etc/systemd/system/%[1]s.service /etc/systemd/system/%[1]s.timer %s %s %s && systemctl daemon-reload",
				alertsUnit, alertsBinary, alertsConfigPath, alertsStatePath)); err != nil {
				return err
			}
			cmd.Println("Alerts are off.")
			return nil
		},
	}
}

// newAlertsRunCmd is one check on the server, started by the timer.
func newAlertsRunCmd() *cobra.Command {
	var configPath, statePath, kubeconfig string
	var test bool
	cmd := &cobra.Command{
		Use:    "run",
		Short:  "Run one check on the server (used by the systemd timer)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := os.ReadFile(configPath)
			if err != nil {
				return err
			}
			var cfg alerts.Config
			if err := json.Unmarshal(raw, &cfg); err != nil {
				return fmt.Errorf("%s: %w", configPath, err)
			}
			client := &http.Client{Timeout: 20 * time.Second}
			if test {
				return alerts.Send(client, cfg, alerts.Message{Firing: []health.Problem{{Key: "test", Summary: "this is only a test: alerts from this server reach you"}}})
			}

			prev := alerts.State{}
			if raw, err := os.ReadFile(statePath); err == nil {
				if err := json.Unmarshal(raw, &prev); err != nil {
					cmd.PrintErrln("warning: discarding unreadable state:", err)
					prev = alerts.State{}
				}
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
			defer cancel()
			problems := gatherProblems(ctx, cfg, kubeconfig, prev)
			next, msg := alerts.Advance(prev, problems, time.Now())
			if !msg.Empty() {
				if err := alerts.Send(client, cfg, msg); err != nil {
					// keep the old notification times so the next run retries,
					// but remember what has been seen
					for key, e := range next {
						e.Notified = prev[key].Notified
						next[key] = e
					}
					for _, r := range msg.Resolved {
						next[r.Key] = prev[r.Key]
					}
					if serr := writeState(statePath, next); serr != nil {
						return errors.Join(err, serr)
					}
					return err
				}
			}
			return writeState(statePath, next)
		},
	}
	cmd.Flags().StringVar(&configPath, "config", alertsConfigPath, "alerts config")
	cmd.Flags().StringVar(&statePath, "state", alertsStatePath, "state between checks")
	cmd.Flags().StringVar(&kubeconfig, "kubeconfig", k3sKubeconfig, "cluster to check")
	cmd.Flags().BoolVar(&test, "test", false, "only send a test message")
	return cmd
}

// apiProblemKey is the cluster itself not answering.
const apiProblemKey = "cluster/api"

// gatherProblems checks the cluster and the disks. While the cluster does
// not answer, what was wrong inside it is unknown rather than resolved, so
// earlier findings are carried over.
func gatherProblems(ctx context.Context, cfg alerts.Config, kubeconfig string, prev alerts.State) []health.Problem {
	var problems []health.Problem
	kc, err := kube.New(kubeconfig)
	if err == nil {
		problems, err = health.Check(ctx, kc.Typed, time.Now())
	}
	if err != nil {
		problems = []health.Problem{{Key: apiProblemKey, Summary: "the cluster does not answer: " + err.Error()}}
		for key, e := range prev {
			if key != apiProblemKey && !strings.HasPrefix(key, "disk/") {
				problems = append(problems, health.Problem{Key: key, Summary: e.Summary})
			}
		}
	}
	if len(cfg.Disks) > 0 {
		// df exits non-zero when one path is missing but still prints the rest
		out, _ := exec.CommandContext(ctx, "df", append([]string{"-P"}, cfg.Disks...)...).Output()
		problems = append(problems, alerts.DiskProblems(string(out))...)
	}
	return problems
}

func writeState(path string, s alerts.State) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".new", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// serverBinary returns a Linux jekyo for the server: this very binary when
// it fits, otherwise the matching release.
func serverBinary(unameArch string) ([]byte, error) {
	arch, ok := map[string]string{"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64"}[strings.TrimSpace(unameArch)]
	if !ok {
		return nil, fmt.Errorf("no jekyo build for server architecture %q", unameArch)
	}
	if runtime.GOOS == "linux" && runtime.GOARCH == arch {
		self, err := os.Executable()
		if err != nil {
			return nil, err
		}
		return os.ReadFile(self)
	}
	if version == "dev" {
		return nil, fmt.Errorf("a dev build for %s/%s cannot run on a linux/%s server; use a release", runtime.GOOS, runtime.GOARCH, arch)
	}
	client := &http.Client{Timeout: 5 * time.Minute}
	asset := "jekyo-linux-" + arch
	want, err := releaseChecksum(client, "v"+version, asset)
	if err != nil {
		return nil, err
	}
	resp, err := client.Get(fmt.Sprintf("%s/download/v%s/%s", releaseBase, version, asset))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("downloading %s: %s", asset, resp.Status)
	}
	var buf bytes.Buffer
	hash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(&buf, hash), resp.Body); err != nil {
		return nil, err
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != want {
		return nil, fmt.Errorf("checksum mismatch for %s: got %s want %s", asset, got, want)
	}
	return buf.Bytes(), nil
}

// contextSSH opens an SSH connection to the selected context's server.
func contextSSH() (contexts.Meta, *sshx.Client, error) {
	store, err := contexts.Open()
	if err != nil {
		return contexts.Meta{}, nil, err
	}
	m, err := store.Resolve(contextFlag)
	if err != nil {
		return contexts.Meta{}, nil, err
	}
	ssh, err := dial(m.SSH)
	return m, ssh, err
}
