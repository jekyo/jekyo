// Package dsl defines and parses jekyo.yaml — one file describing an app's
// services end to end: image or build steps, runtime config, HTTP routing,
// volumes, GPU. Compose-inspired, Kubernetes-honest (see SPEC.md §3).
package dsl

import (
	"fmt"
)

// App is the root of a jekyo.yaml.
type App struct {
	Name string `yaml:"app"`
	// Description and Icon are catalog/dashboard metadata (SPEC §4.1).
	Description string             `yaml:"description"`
	Icon        string             `yaml:"icon"`
	Services    map[string]Service `yaml:"services"`
	Volumes     map[string]Volume  `yaml:"volumes"`
	// Inputs exist only in templates; `jekyo init` resolves and strips
	// them. A deployable app must not carry unresolved inputs.
	Inputs map[string]Input `yaml:"inputs"`
}

// Input is a template parameter (SPEC §4.1).
type Input struct {
	Kind    string `yaml:"kind"` // domain | secret | string | size
	Prompt  string `yaml:"prompt"`
	Default string `yaml:"default"`
	// Required defaults to true, except for secrets (auto-generated) and
	// inputs with a default.
	Required *bool `yaml:"required"`
}

// IsRequired resolves the Required default.
func (i Input) IsRequired() bool {
	if i.Required != nil {
		return *i.Required
	}
	return i.Kind != "secret" && i.Default == ""
}

type Service struct {
	Image   string   `yaml:"image"`
	Build   *Build   `yaml:"build"`
	Command []string `yaml:"command"`
	Args    []string `yaml:"args"`

	Env  map[string]string `yaml:"env"`
	Port int               `yaml:"port"`
	// Ports lists container ports when a service exposes several; Port is
	// sugar for a one-element list. The first port is the "main" port used
	// as the default HTTP/probe target.
	Ports []int `yaml:"ports"`

	HTTP      *HTTP     `yaml:"http"`
	Expose    []Expose  `yaml:"expose"`
	Resources Resources `yaml:"resources"`
	// Secrets are env vars delivered via a Kubernetes Secret and
	// secretKeyRef instead of inline literals (issue #1).
	Secrets map[string]string `yaml:"secrets"`
	// Files mounts operator-supplied files: plain content becomes a
	// ConfigMap, interpolated content a Secret (issue #8).
	Files map[string]FileMount `yaml:"files"`
	// Init containers run to completion before the service starts,
	// inheriting env, secrets and volumes (issue #13).
	Init map[string]Init `yaml:"init"`
	// Sidecars share the pod: volumes and localhost (issue #9).
	Sidecars map[string]Sidecar `yaml:"sidecars"`
	// StopGrace is terminationGracePeriodSeconds (issue #7).
	StopGrace int `yaml:"stop-grace"`
	// Shm sizes /dev/shm via a memory-backed emptyDir (issue #3).
	Shm string `yaml:"shm"`
	// Caps adds Linux capabilities, e.g. NET_ADMIN (issue #2).
	Caps []string `yaml:"caps"`
	// Security tightens the container security context (issue #6).
	Security *Security `yaml:"security"`
	// Network selects host networking and egress policy (issues #2, #5).
	Network *Network `yaml:"network"`
	// Placement pins the service to nodes (issue #11).
	Placement *Placement `yaml:"placement"`
	// Metrics declares a scrape endpoint (issue #12).
	Metrics *Metrics `yaml:"metrics"`
	// Schedule turns the service into a CronJob (cron syntax, e.g.
	// "0 3 * * *"): image/build + command run on that schedule. Mutually
	// exclusive with http, replicas and expose, which all need a stable
	// network identity. Volumes are allowed: the job mounts a standalone
	// claim, and ConcurrencyPolicy Forbid keeps runs from overlapping on
	// it (issue #35).
	Schedule string  `yaml:"schedule"`
	Replicas *int    `yaml:"replicas"`
	Stateful *bool   `yaml:"stateful"`
	Health   *Health `yaml:"health"`
	GPU      GPU     `yaml:"gpu"`
	// Volumes maps a volume name (declared top-level) to a mount: either
	// a plain path string or {path, subpath} to share one volume between
	// services.
	Volumes map[string]VolumeMount `yaml:"volumes"`
}

// VolumeMount accepts a string (the mount path) or a mapping with an
// optional subpath, letting several services share one volume.
type VolumeMount struct {
	Path    string `yaml:"path"`
	Subpath string `yaml:"subpath"`
}

func (v *VolumeMount) UnmarshalYAML(unmarshal func(any) error) error {
	var s string
	if err := unmarshal(&s); err == nil {
		v.Path = s
		return nil
	}
	type raw VolumeMount
	var r raw
	if err := unmarshal(&r); err != nil {
		return fmt.Errorf("volume mount: expected a path or {path, subpath}: %w", err)
	}
	*v = VolumeMount(r)
	return nil
}

type Build struct {
	Context    string            `yaml:"context"`
	Dockerfile string            `yaml:"dockerfile"`
	Inline     string            `yaml:"inline"`
	Args       map[string]string `yaml:"args"`
	// SSH forwards the local SSH agent into the build
	// (BuildKit --mount=type=ssh), so a Dockerfile can fetch private
	// dependencies over git+ssh (issue #34).
	SSH bool `yaml:"ssh"`
	// Secrets are build-time credentials delivered through BuildKit
	// (--mount=type=secret,id=<key>), never through build args: args are
	// recorded in image history. Values follow the files: shape — a local
	// path, or {from: ${VAR}} for interpolated content (issue #34).
	Secrets map[string]FileMount `yaml:"secrets"`
}

type HTTP struct {
	Domain string `yaml:"domain"`
	// Domains publishes the route on several hosts (issue #23); exclusive
	// with Domain. Every other field applies to each host.
	Domains []string `yaml:"domains"`
	Path    string   `yaml:"path"`
	// TLS defaults to true; certificates are issued automatically when the
	// server was installed with a domain.
	TLS  *bool  `yaml:"tls"`
	Auth string `yaml:"auth"`
	// Redirect makes this a pure routing rule: requests to Domain are
	// answered by the ingress with a permanent redirect to this host (or
	// URL). A redirect service runs no container and defines nothing else.
	Redirect string `yaml:"redirect"`
	// WebSocket opts the route into HTTP Upgrade handling. Contour disables
	// WebSocket upgrades by default and returns 403 unless the matching
	// paths are named in projectcontour.io/websocket-routes (issue #22).
	// true enables it on the route's path; a list names specific paths.
	WebSocket WebSocket `yaml:"websocket"`
	// Timeout is the ingress's upstream response timeout ("30s", "5m",
	// "infinity"). Contour's default of 15s answers longer requests with a
	// 504 even when the service completes them (issue #25).
	Timeout string `yaml:"timeout"`
	// ForceHTTPS answers plain-HTTP requests with a 301 to the https URL
	// instead of serving them in the clear. Off by default: Contour applies
	// require_tls to the whole virtual host, which also covers the HTTP-01
	// challenge path kcert adds while issuing a certificate (issue #31).
	ForceHTTPS bool `yaml:"force-https"`
}

// Hosts returns the hosts the route answers on, in declaration order.
func (h *HTTP) Hosts() []string {
	if h.Domain != "" {
		return []string{h.Domain}
	}
	return h.Domains
}

// WebSocket is either a bool (websocket: true) or a list of paths
// (websocket: ["/ws", "/viewer"]) in the DSL.
type WebSocket struct {
	Enabled bool
	Paths   []string
}

// UnmarshalYAML accepts a bool or a sequence of path strings.
func (w *WebSocket) UnmarshalYAML(unmarshal func(any) error) error {
	var b bool
	if err := unmarshal(&b); err == nil {
		w.Enabled = b
		return nil
	}
	var paths []string
	if err := unmarshal(&paths); err != nil {
		return fmt.Errorf("websocket must be true/false or a list of paths")
	}
	w.Enabled = len(paths) > 0
	w.Paths = paths
	return nil
}

// Expose publishes a raw TCP/UDP port on the node (NodePort).
type Expose struct {
	Port     int    `yaml:"port"`     // container port
	Node     int    `yaml:"node"`     // node port (30000-32767)
	Host     int    `yaml:"host"`     // host port, any conventional number (issue #10)
	Protocol string `yaml:"protocol"` // tcp (default) | udp
}

// Resources uses flat keys: cpu/memory are guaranteed (requests),
// cpu-max/memory-max are hard caps (limits). Unset means unset.
type Resources struct {
	CPU       string `yaml:"cpu"`
	Memory    string `yaml:"memory"`
	CPUMax    string `yaml:"cpu-max"`
	MemoryMax string `yaml:"memory-max"`
}

type Health struct {
	Path string `yaml:"path"`
	Port int    `yaml:"port"`
	// Command runs an exec probe instead of an HTTP one.
	Command []string `yaml:"command"`
	// Grace is the startup budget in seconds (startupProbe); the app may
	// take this long to become healthy before liveness applies. Default 60.
	Grace int `yaml:"grace"`
	// Timeout is how many seconds one probe may take; 0 keeps the
	// Kubernetes default of 1.
	Timeout int `yaml:"timeout"`
}

// GraceSeconds resolves the startup budget default.
func (h Health) GraceSeconds() int {
	if h.Grace <= 0 {
		return 60
	}
	return h.Grace
}

// FileMount is either a local file path (plain content, ConfigMap) or a
// mapping with interpolated content (Secret) and an optional mode.
type FileMount struct {
	Path string `yaml:"path"` // local file, relative to jekyo.yaml
	From string `yaml:"from"` // literal/interpolated content
	Mode string `yaml:"mode"` // e.g. "0600"; default 0644 plain, 0600 secret
	// Content is hydrated from Path by the loader before compile.
	Content string `yaml:"-"`
}

func (f *FileMount) UnmarshalYAML(unmarshal func(any) error) error {
	var s string
	if err := unmarshal(&s); err == nil {
		f.Path = s
		return nil
	}
	type raw FileMount
	var r raw
	if err := unmarshal(&r); err != nil {
		return fmt.Errorf("files: expected a local path or {from, mode}: %w", err)
	}
	*f = FileMount(r)
	return nil
}

// Init is a run-to-completion container started before the service.
type Init struct {
	Image   string            `yaml:"image"` // default: the service's image
	Command []string          `yaml:"command"`
	Args    []string          `yaml:"args"`
	Env     map[string]string `yaml:"env"`
	// Caps and Security override the service's for this container only;
	// privileged setup runs here and exits, the workload stays unprivileged
	// (issue #20).
	Caps     []string  `yaml:"caps"`
	Security *Security `yaml:"security"`
}

// Sidecar is an extra container in the service's pod.
type Sidecar struct {
	Image     string                 `yaml:"image"`
	Build     *Build                 `yaml:"build"`
	Command   []string               `yaml:"command"`
	Args      []string               `yaml:"args"`
	Env       map[string]string      `yaml:"env"`
	Port      int                    `yaml:"port"`
	Ports     []int                  `yaml:"ports"`
	Resources Resources              `yaml:"resources"`
	Volumes   map[string]VolumeMount `yaml:"volumes"`
	// Caps and Security are this sidecar's own (issue #20).
	Caps     []string  `yaml:"caps"`
	Security *Security `yaml:"security"`
}

// AllPorts is the sidecar's deduplicated port list.
func (sc Sidecar) AllPorts() []int {
	var out []int
	seen := map[int]bool{}
	for _, p := range append([]int{sc.Port}, sc.Ports...) {
		if p != 0 && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// Security tightens the container security context.
type Security struct {
	RunAs           *int64 `yaml:"run-as"`
	ReadOnlyRoot    bool   `yaml:"read-only-root"`
	NoNewPrivileges *bool  `yaml:"no-new-privileges"`
	// AppArmor selects the container's AppArmor profile:
	// "runtime-default" (the default when unset), "unconfined", or
	// "localhost/<profile>" for one loaded on the node. It maps 1:1 onto
	// securityContext.appArmorProfile. "unconfined" drops confinement for
	// the container and exists as an escape hatch for a broken host
	// profile, not as a routine setting (issue #33).
	AppArmor string `yaml:"apparmor"`
}

// Network selects host networking and egress policy.
type Network struct {
	Host bool `yaml:"host"`
	// Egress: "" (open, default), "restricted" (public internet + DNS
	// only; RFC1918, link-local, metadata and cluster denied), or
	// "internal" (cluster + DNS only).
	Egress string   `yaml:"egress"`
	Allow  []string `yaml:"allow"` // CIDR exceptions to the preset
}

// Placement pins a service to nodes.
type Placement struct {
	Selector map[string]string `yaml:"selector"`
	Tolerate []Toleration      `yaml:"tolerate"`
}

type Toleration struct {
	Key    string `yaml:"key"`
	Value  string `yaml:"value"`
	Effect string `yaml:"effect"` // NoSchedule | PreferNoSchedule | NoExecute
}

// Metrics declares a Prometheus-style scrape endpoint.
type Metrics struct {
	Path string `yaml:"path"` // default /metrics
	Port int    `yaml:"port"` // default: main port
}

// GPU accepts either a count (`gpu: 1`) or a mapping
// (`gpu: {count: 2, devices: "0,2"}`).
type GPU struct {
	Count   int    `yaml:"count"`
	Devices string `yaml:"devices"`
}

func (g *GPU) UnmarshalYAML(unmarshal func(any) error) error {
	var n int
	if err := unmarshal(&n); err == nil {
		g.Count = n
		return nil
	}
	type raw GPU // avoid recursion
	var r raw
	if err := unmarshal(&r); err != nil {
		return fmt.Errorf("gpu: expected a count or {count, devices}: %w", err)
	}
	*g = GPU(r)
	return nil
}

func (g GPU) Enabled() bool { return g.Count > 0 || g.Devices != "" }

// CountOrOne is how many GPUs to request. `gpu: {devices: "1"}` names a
// card without a count, which means one.
func (g GPU) CountOrOne() int {
	if g.Count < 1 {
		return 1
	}
	return g.Count
}

type Volume struct {
	Size  string `yaml:"size"`
	Class string `yaml:"class"`
	// Access is the claim's access mode: rwo (default) or rwx (issue #14).
	Access string `yaml:"access"`
	// Backup schedules restic snapshots of this volume to the cluster's
	// configured S3 target (jekyo backup config).
	Backup *VolumeBackup `yaml:"backup"`
	// PerReplica gives every replica of its service an independent claim
	// (the StatefulSet's volumeClaimTemplate), which is what lets a
	// service with local state run more than one replica. Required for
	// replicas > 1; the default shares one claim (issue #36).
	PerReplica bool `yaml:"per-replica"`
}

// VolumeBackup configures scheduled backups for one volume.
type VolumeBackup struct {
	Schedule string `yaml:"schedule"` // cron, e.g. "0 3 * * *"
	Keep     int    `yaml:"keep"`     // snapshots to retain (default 7)
}

// KeepCount defaults to 7.
func (b VolumeBackup) KeepCount() int {
	if b.Keep <= 0 {
		return 7
	}
	return b.Keep
}

// MainPort is the service's primary container port (Port, or the first of
// Ports), 0 when none.
func (s Service) MainPort() int {
	if s.Port != 0 {
		return s.Port
	}
	if len(s.Ports) > 0 {
		return s.Ports[0]
	}
	return 0
}

// AllPorts is the deduplicated union of Port and Ports, in declaration order.
func (s Service) AllPorts() []int {
	var out []int
	seen := map[int]bool{}
	for _, p := range append([]int{s.Port}, s.Ports...) {
		if p != 0 && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// IsStateful reports whether the service compiles to a StatefulSet: explicit
// stateful: true, or implied by mounting volumes.
func (s Service) IsStateful() bool {
	if s.Stateful != nil {
		return *s.Stateful
	}
	return len(s.Volumes) > 0
}

// ReplicaCount defaults to 1.
func (s Service) ReplicaCount() int {
	if s.Replicas != nil {
		return *s.Replicas
	}
	return 1
}
