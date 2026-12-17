package provision

import (
	"strings"
	"testing"
)

func TestK3sReleasesAreStepwise(t *testing.T) {
	for i, r := range k3sReleases {
		v, err := parseK3s(r)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			continue
		}
		prev, _ := parseK3s(k3sReleases[i-1])
		if v[0] != prev[0] || v[1] != prev[1]+1 {
			t.Errorf("%s does not follow %s by one minor", r, k3sReleases[i-1])
		}
	}
	if k3sReleases[len(k3sReleases)-1] != DefaultK3sVersion {
		t.Errorf("new servers get %s but upgrades end at %s", DefaultK3sVersion, k3sReleases[len(k3sReleases)-1])
	}
}

func TestUpgradePath(t *testing.T) {
	path, err := UpgradePath("v1.31.5+k3s1")
	if err != nil || len(path) != len(k3sReleases) {
		t.Errorf("from 1.31.5: %v %v", path, err)
	}
	if path, err := UpgradePath(DefaultK3sVersion); err != nil || len(path) != 0 {
		t.Errorf("already newest: %v %v", path, err)
	}
	if path, err := UpgradePath("v1.99.0+k3s1"); err != nil || len(path) != 0 {
		t.Errorf("newer than known: %v %v", path, err)
	}
	if _, err := UpgradePath("v1.28.2+k3s1"); err == nil {
		t.Error("a gap must be refused, not jumped")
	}
	if _, err := UpgradePath("garbage"); err == nil {
		t.Error("garbage version accepted")
	}
}

func TestConvergeVersion(t *testing.T) {
	for _, tc := range []struct{ installed, requested, want, err string }{
		{"", "", DefaultK3sVersion, ""},
		{"", "v1.33.1+k3s1", "v1.33.1+k3s1", ""},
		{"v1.31.5+k3s1", "", "v1.31.5+k3s1", ""},
		{"v1.99.1+k3s1", "", "v1.99.1+k3s1", ""},
		{"v1.31.5+k3s1", "v1.32.13+k3s1", "v1.32.13+k3s1", ""},
		{"v1.31.5+k3s1", "v1.33.1+k3s1", "", "skips"},
		{"v1.32.5+k3s1", "v1.31.5+k3s1", "", "downgrading"},
	} {
		got, err := convergeVersion(tc.installed, tc.requested)
		if got != tc.want || (tc.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("installed %q requested %q: %q %v", tc.installed, tc.requested, got, err)
		}
	}
}
