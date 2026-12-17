// Package registry is a minimal Docker Registry v2 API client, used to skip
// already-pushed builds and to power `jekyo images`.
package registry

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"time"
)

type Client struct {
	// BaseURL like http://127.0.0.1:41539 (tunnel) or https://registry.example.com
	BaseURL  string
	Username string
	Password string
	HTTP     *http.Client
}

func New(baseURL, user, pass string) *Client {
	return &Client{
		BaseURL:  baseURL,
		Username: user,
		Password: pass,
		HTTP:     &http.Client{Timeout: 30 * time.Second},
	}
}

func (c *Client) do(method, path string, accept string) (*http.Response, error) {
	req, err := http.NewRequest(method, c.BaseURL+path, nil)
	if err != nil {
		return nil, err
	}
	if c.Username != "" {
		req.SetBasicAuth(c.Username, c.Password)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	return c.HTTP.Do(req)
}

const manifestAccept = "application/vnd.docker.distribution.manifest.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json"

// HasTag reports whether repo:tag already exists.
func (c *Client) HasTag(repo, tag string) (bool, error) {
	resp, err := c.do(http.MethodHead, fmt.Sprintf("/v2/%s/manifests/%s", repo, tag), manifestAccept)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	case http.StatusUnauthorized:
		return false, fmt.Errorf("registry auth failed (check the credentials in 'jekyo context show --show-secrets')")
	default:
		return false, fmt.Errorf("registry: unexpected status %d for %s:%s", resp.StatusCode, repo, tag)
	}
}

// Repositories lists all repos in the registry.
func (c *Client) Repositories() ([]string, error) {
	resp, err := c.do(http.MethodGet, "/v2/_catalog?n=1000", "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("registry catalog: status %d", resp.StatusCode)
	}
	var body struct {
		Repositories []string `json:"repositories"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	return body.Repositories, nil
}

// Tags lists tags for one repository.
func (c *Client) Tags(repo string) ([]string, error) {
	resp, err := c.do(http.MethodGet, fmt.Sprintf("/v2/%s/tags/list", repo), "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("registry tags %s: status %d", repo, resp.StatusCode)
	}
	var body struct {
		Tags []string `json:"tags"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	return body.Tags, nil
}

// Manifest is one stored manifest: an image, or an index pointing at
// several (buildx writes an index even for a single platform, to attach
// provenance).
type Manifest struct {
	Digest   string
	Children []string // digests an index points at; empty for an image
}

// Manifest resolves a tag or digest. found is false when it does not exist.
func (c *Client) Manifest(repo, ref string) (m Manifest, found bool, _ error) {
	resp, err := c.do(http.MethodGet, fmt.Sprintf("/v2/%s/manifests/%s", repo, ref), manifestAccept)
	if err != nil {
		return m, false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return m, false, nil
	default:
		return m, false, fmt.Errorf("registry manifest %s:%s: status %d", repo, ref, resp.StatusCode)
	}
	var body struct {
		Manifests []struct {
			Digest string `json:"digest"`
		} `json:"manifests"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return m, false, fmt.Errorf("registry manifest %s:%s: %w", repo, ref, err)
	}
	m.Digest = resp.Header.Get("Docker-Content-Digest")
	if m.Digest == "" {
		return m, false, fmt.Errorf("registry manifest %s:%s: no digest in the answer", repo, ref)
	}
	for _, child := range body.Manifests {
		m.Children = append(m.Children, child.Digest)
	}
	return m, true, nil
}

// DeleteManifest removes a manifest and every tag pointing at it. The
// layers stay on disk until the registry's garbage collector runs.
func (c *Client) DeleteManifest(repo, digest string) error {
	resp, err := c.do(http.MethodDelete, fmt.Sprintf("/v2/%s/manifests/%s", repo, digest), "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("deleting %s@%s: status %d", repo, digest, resp.StatusCode)
	}
	return nil
}

// Unused picks what can go from one repository: the tags that are not
// needed, and the manifests only they reach. Two tags can share a manifest
// (identical builds) and two indexes can share a child, so anything a
// needed tag reaches is kept.
func Unused(tags map[string]Manifest, needed func(tag string) bool) (unusedTags, digests []string) {
	keep := map[string]bool{}
	for tag, m := range tags {
		if needed(tag) {
			keep[m.Digest] = true
			for _, child := range m.Children {
				keep[child] = true
			}
		}
	}
	drop := map[string]bool{}
	for tag, m := range tags {
		if needed(tag) || keep[m.Digest] {
			continue
		}
		unusedTags = append(unusedTags, tag)
		for _, d := range append([]string{m.Digest}, m.Children...) {
			if !keep[d] {
				drop[d] = true
			}
		}
	}
	for d := range drop {
		digests = append(digests, d)
	}
	sort.Strings(unusedTags)
	sort.Strings(digests)
	return unusedTags, digests
}
