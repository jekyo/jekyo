package registry

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestUnused(t *testing.T) {
	tags := map[string]Manifest{
		"live":  {Digest: "A", Children: []string{"a1", "shared"}},
		"twin":  {Digest: "A", Children: []string{"a1", "shared"}}, // same image under another tag
		"old":   {Digest: "B", Children: []string{"b1", "shared"}},
		"plain": {Digest: "C"},
	}
	gone, digests := Unused(tags, func(tag string) bool { return tag == "live" })
	if !reflect.DeepEqual(gone, []string{"old", "plain"}) || !reflect.DeepEqual(digests, []string{"B", "C", "b1"}) {
		t.Fatalf("tags %v digests %v", gone, digests)
	}
	if gone, digests := Unused(tags, func(string) bool { return true }); gone != nil || digests != nil {
		t.Fatalf("everything needed, yet %v %v", gone, digests)
	}
}

func TestManifest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/app/web/manifests/idx":
			w.Header().Set("Docker-Content-Digest", "sha256:idx")
			w.Write([]byte(`{"manifests":[{"digest":"sha256:one"},{"digest":"sha256:two"}]}`))
		case "/v2/app/web/manifests/broken":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := New(srv.URL, "", "")
	m, found, err := c.Manifest("app/web", "idx")
	if err != nil || !found || m.Digest != "sha256:idx" || len(m.Children) != 2 {
		t.Fatalf("%+v %v %v", m, found, err)
	}
	if _, found, err := c.Manifest("app/web", "gone"); found || err != nil {
		t.Fatalf("missing: %v %v", found, err)
	}
	if _, _, err := c.Manifest("app/web", "broken"); err == nil {
		t.Fatal("a server error must not look like a missing manifest")
	}
}
