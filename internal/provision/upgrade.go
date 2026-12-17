package provision

import (
	_ "embed"
	"fmt"
	"strings"
)

//go:embed files/k3s-upgrade.sh
var k3sUpgradeScript []byte

// k3sReleases is one release per minor, oldest first. Kubernetes supports
// moving one minor at a time, so an upgrade walks this list. The last entry
// is what a new server gets; extend it only after upgrading a server
// through every step.
var k3sReleases = []string{
	"v1.31.14+k3s1",
	"v1.32.13+k3s1",
	"v1.33.13+k3s2",
	"v1.34.13+k3s1",
	"v1.35.11+k3s1",
	"v1.36.7+k3s1",
}

// parseK3s splits "v1.31.5+k3s1" into comparable numbers.
func parseK3s(v string) ([4]int, error) {
	var n [4]int
	if c, err := fmt.Sscanf(v, "v%d.%d.%d+k3s%d", &n[0], &n[1], &n[2], &n[3]); err != nil || c != 4 {
		return n, fmt.Errorf("%q is not a k3s version like %s", v, DefaultK3sVersion)
	}
	return n, nil
}

func lessK3s(a, b [4]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// UpgradePath lists the releases to step through from current to the newest
// known one. Empty means there is nothing to do.
func UpgradePath(current string) ([]string, error) {
	cur, err := parseK3s(current)
	if err != nil {
		return nil, err
	}
	var path []string
	for _, r := range k3sReleases {
		v, err := parseK3s(r)
		if err != nil {
			return nil, err
		}
		if !lessK3s(cur, v) {
			continue
		}
		if v[0] != cur[0] || v[1] > cur[1]+1 {
			return nil, fmt.Errorf("k3s %s is too old for this jekyo to upgrade: the next step it knows is %s", current, r)
		}
		path = append(path, r)
		cur = v
	}
	return path, nil
}

// convergeVersion picks the k3s version for `server install`. Re-running
// install converges flags; it must not move a running cluster between
// versions as a side effect, and going back corrupts the datastore.
func convergeVersion(installed, requested string) (string, error) {
	if installed == "" {
		if requested == "" {
			return DefaultK3sVersion, nil
		}
		return requested, nil
	}
	if requested == "" || requested == installed {
		return installed, nil
	}
	cur, err := parseK3s(installed)
	if err != nil {
		return "", err
	}
	want, err := parseK3s(requested)
	if err != nil {
		return "", err
	}
	if lessK3s(want, cur) {
		return "", fmt.Errorf("the server runs k3s %s; downgrading to %s is not supported", installed, requested)
	}
	if want[0] != cur[0] || want[1] > cur[1]+1 {
		return "", fmt.Errorf("the server runs k3s %s; %s skips Kubernetes minor versions. Use: jekyo server upgrade", installed, requested)
	}
	return requested, nil
}

// Upgrade moves k3s to one release. The work runs as its own systemd unit,
// so losing the SSH connection halfway does not abandon it.
func (in *Installer) Upgrade(version string) error {
	const (
		script = "/var/lib/jekyo/k3s-upgrade.sh"
		log    = "/var/lib/jekyo/k3s-upgrade.log"
	)
	return in.step("upgrading to k3s "+version, func() error {
		if err := in.SSH.WriteFile(script, k3sUpgradeScript, "0700"); err != nil {
			return err
		}
		_, err := in.SSH.Run(fmt.Sprintf("systemd-run --quiet --collect --wait --unit=jekyo-k3s-upgrade bash -c '%s %s >%s 2>&1'", script, version, log))
		if err == nil {
			return nil
		}
		out, rerr := in.SSH.ReadFile(log)
		if rerr != nil {
			return err
		}
		return fmt.Errorf("%s", strings.TrimSpace(string(out)))
	})
}
