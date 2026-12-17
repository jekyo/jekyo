package dsl

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/goccy/go-yaml"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation"
)

// Parse reads a jekyo.yaml. env provides values for ${VAR} interpolation.
// Interpolation applies to env:, secrets:, files:, build.secrets: and the
// http: hosts (domain/domains/redirect, issue #38) — not to commands or
// inline Dockerfiles, which legitimately contain ${...} of their own.
// Hosts are resolved before validation, so the DNS check sees the real
// name rather than the literal ${VAR}.
func Parse(data []byte, env map[string]string) (*App, error) {
	var app App
	if err := yaml.UnmarshalWithOptions(data, &app, yaml.Strict()); err != nil {
		return nil, fmt.Errorf("jekyo.yaml: %w", err)
	}
	if len(app.Inputs) > 0 {
		// Template with unresolved inputs: skip interpolation so validate
		// reports the real problem (use jekyo init) instead of a missing
		// variable.
		return nil, validate(&app)
	}
	for name, svc := range app.Services {
		for k, v := range svc.Env {
			iv, err := interpolate(v, env)
			if err != nil {
				return nil, fmt.Errorf("service %s: env %s: %w", name, k, err)
			}
			svc.Env[k] = iv
		}
		for k, v := range svc.Secrets {
			iv, err := interpolate(v, env)
			if err != nil {
				return nil, fmt.Errorf("service %s: secrets %s: %w", name, k, err)
			}
			svc.Secrets[k] = iv
		}
		for path, f := range svc.Files {
			if f.From != "" {
				iv, err := interpolate(f.From, env)
				if err != nil {
					return nil, fmt.Errorf("service %s: files %s: %w", name, path, err)
				}
				f.Content = iv
				svc.Files[path] = f
			}
		}
		// http hosts are per-environment by nature; resolve them before
		// validate() sees them (issue #38)
		if h := svc.HTTP; h != nil {
			iv, err := interpolate(h.Domain, env)
			if err != nil {
				return nil, fmt.Errorf("service %s: http.domain: %w", name, err)
			}
			h.Domain = iv
			for i, d := range h.Domains {
				iv, err := interpolate(d, env)
				if err != nil {
					return nil, fmt.Errorf("service %s: http.domains[%d]: %w", name, i, err)
				}
				h.Domains[i] = iv
			}
			iv, err = interpolate(h.Redirect, env)
			if err != nil {
				return nil, fmt.Errorf("service %s: http.redirect: %w", name, err)
			}
			h.Redirect = iv
		}
		// build secrets carry credentials, so they interpolate like
		// secrets: rather than being read from the manifest (issue #34)
		if svc.Build != nil {
			for id, f := range svc.Build.Secrets {
				if f.From == "" {
					continue
				}
				iv, err := interpolate(f.From, env)
				if err != nil {
					return nil, fmt.Errorf("service %s: build.secrets %s: %w", name, id, err)
				}
				f.Content = iv
				svc.Build.Secrets[id] = f
			}
		}
		for iname, ic := range svc.Init {
			for k, v := range ic.Env {
				iv, err := interpolate(v, env)
				if err != nil {
					return nil, fmt.Errorf("service %s: init %s env %s: %w", name, iname, k, err)
				}
				ic.Env[k] = iv
			}
			_ = iname
		}
	}
	if err := validate(&app); err != nil {
		return nil, err
	}
	return &app, nil
}

// ParseFile is Parse over a file, with the process environment (plus
// extraEnv overrides) available for interpolation.
func ParseFile(path string, extraEnv map[string]string) (*App, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	for k, v := range extraEnv {
		env[k] = v
	}
	app, err := Parse(data, env)
	if err != nil {
		return nil, err
	}
	base := filepath.Dir(path)
	for name, svc := range app.Services {
		// render is the validation gate; a missing dockerfile must fail
		// here, not at jekyo up (issue #17)
		if svc.Build != nil && svc.Build.Dockerfile != "" {
			df := filepath.Join(base, svc.Build.Context, svc.Build.Dockerfile)
			if svc.Build.Context == "" {
				df = filepath.Join(base, svc.Build.Dockerfile)
			}
			if _, err := os.Stat(df); err != nil {
				return nil, fmt.Errorf("service %s: build.dockerfile %q not found at %s", name, svc.Build.Dockerfile, df)
			}
		}
		for mount, f := range svc.Files {
			if f.Path != "" {
				content, err := os.ReadFile(filepath.Join(base, f.Path))
				if err != nil {
					return nil, fmt.Errorf("service %s: files %s: %w", name, mount, err)
				}
				f.Content = string(content)
				svc.Files[mount] = f
			}
		}
		// build secrets given as a path are read here, like files: — a
		// missing credential must fail at render, not at build (issue #34)
		if svc.Build != nil {
			for id, f := range svc.Build.Secrets {
				if f.Path == "" {
					continue
				}
				content, err := os.ReadFile(filepath.Join(base, f.Path))
				if err != nil {
					return nil, fmt.Errorf("service %s: build.secrets %s: %w", name, id, err)
				}
				f.Content = string(content)
				svc.Build.Secrets[id] = f
			}
		}
	}
	return app, nil
}

var interpRe = regexp.MustCompile(`\$\$|\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// interpolate expands ${VAR}; $$ escapes a literal $. Unset variables are a
// hard error — silent empty strings hide misconfiguration.
func interpolate(s string, env map[string]string) (string, error) {
	var missing []string
	out := interpRe.ReplaceAllStringFunc(s, func(m string) string {
		if m == "$$" {
			return "$"
		}
		name := m[2 : len(m)-1]
		v, ok := env[name]
		if !ok {
			missing = append(missing, name)
			return m
		}
		return v
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("undefined variable ${%s} (set it in the environment or --env-file)", strings.Join(missing, "}, ${"))
	}
	return out, nil
}

var nameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)

// buildSecretIDRe matches what BuildKit accepts as a --mount=type=secret id.
var buildSecretIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// apparmorLocalhostRe matches "localhost/<profile>", a profile loaded on
// the node (issue #33).
var apparmorLocalhostRe = regexp.MustCompile(`^localhost/[A-Za-z0-9._-]{1,200}$`)

// validAppArmor reports whether a security.apparmor value is one of the
// three profile types Kubernetes accepts.
func validAppArmor(v string) bool {
	switch v {
	case "", "runtime-default", "unconfined":
		return true
	}
	return apparmorLocalhostRe.MatchString(v)
}

func validate(app *App) error {
	var errs []string
	bad := func(format string, args ...any) {
		errs = append(errs, fmt.Sprintf(format, args...))
	}

	if app.Name == "" {
		bad("app: name is required")
	} else if !nameRe.MatchString(app.Name) {
		bad("app: %q must be lowercase alphanumeric/dashes (max 40 chars)", app.Name)
	}
	if len(app.Services) == 0 {
		bad("services: at least one service is required")
	}
	if len(app.Inputs) > 0 {
		bad("inputs: this file is a template with unresolved inputs — start from it with 'jekyo init'")
	}

	hostOwner := map[string]string{} // http host -> service, across the file
	for _, name := range sortedKeys(app.Services) {
		svc := app.Services[name]
		p := "service " + name
		if !nameRe.MatchString(name) {
			bad("%s: name must be lowercase alphanumeric/dashes", p)
		}
		isRedirect := svc.HTTP != nil && svc.HTTP.Redirect != ""
		if isRedirect {
			// a redirect is pure routing: nothing may run
			if svc.Image != "" || svc.Build != nil || len(svc.AllPorts()) > 0 ||
				len(svc.Volumes) > 0 || len(svc.Env) > 0 || svc.Schedule != "" ||
				len(svc.Expose) > 0 || svc.Health != nil || svc.GPU.Count > 0 {
				bad("%s: http.redirect services define only http.domain(s) and http.redirect", p)
			}
		} else {
			if svc.Image == "" && svc.Build == nil {
				bad("%s: needs image: or build:", p)
			}
		}
		if svc.Image != "" && svc.Build != nil {
			bad("%s: image: and build: are mutually exclusive", p)
		}
		if b := svc.Build; b != nil {
			if b.Dockerfile != "" && b.Inline != "" {
				bad("%s: build.dockerfile and build.inline are mutually exclusive", p)
			}
			for _, id := range sortedKeys(b.Secrets) {
				f := b.Secrets[id]
				if !buildSecretIDRe.MatchString(id) {
					bad("%s: build.secrets %q must be a BuildKit secret id (letters, digits, dash, underscore, dot)", p, id)
				}
				switch {
				case f.Path == "" && f.From == "":
					bad("%s: build.secrets %s needs a local path or from:", p, id)
				case f.Path != "" && f.From != "":
					bad("%s: build.secrets %s: path and from: are mutually exclusive", p, id)
				}
			}
		}
		if svc.HTTP != nil {
			if svc.HTTP.Domain != "" && svc.HTTP.Domains != nil {
				bad("%s: http.domain and http.domains are mutually exclusive", p)
			} else if svc.HTTP.Domain == "" && len(svc.HTTP.Domains) == 0 {
				bad("%s: http.domain (or a non-empty http.domains list) is required", p)
			}
			for _, host := range svc.HTTP.Hosts() {
				// kcert issues over HTTP-01 only, so wildcards can never
				// get a certificate; a comma would render an invalid host
				if errs := validation.IsDNS1123Subdomain(host); len(errs) > 0 {
					bad("%s: %q is not a valid domain (lowercase DNS name, no wildcards)", p, host)
				} else if other, dup := hostOwner[host]; dup {
					if other == name {
						bad("%s: %s is listed twice", p, host)
					} else {
						bad("%s: %s is also served by service %s", p, host, other)
					}
				} else {
					hostOwner[host] = name
				}
			}
			if !isRedirect && svc.MainPort() == 0 {
				bad("%s: http requires a port", p)
			}
			if svc.HTTP.Auth != "" && svc.HTTP.Auth != "basic" {
				bad("%s: http.auth must be \"basic\"", p)
			}
			if isRedirect && svc.HTTP.WebSocket.Enabled {
				bad("%s: http.websocket has no effect on a redirect service", p)
			}
			if svc.HTTP.ForceHTTPS {
				if isRedirect {
					bad("%s: http.force-https has no effect on a redirect service", p)
				} else if svc.HTTP.TLS != nil && !*svc.HTTP.TLS {
					bad("%s: http.force-https needs http.tls", p)
				}
			}
			if t := svc.HTTP.Timeout; t != "" {
				if isRedirect {
					bad("%s: http.timeout has no effect on a redirect service", p)
				} else if d, err := time.ParseDuration(t); t != "infinity" && (err != nil || d <= 0) {
					bad("%s: http.timeout %q must be a positive duration (30s, 5m) or infinity", p, t)
				}
			}
		}
		for _, e := range svc.Expose {
			if e.Port == 0 {
				bad("%s: expose.port is required", p)
			}
			if e.Node != 0 && (e.Node < 30000 || e.Node > 32767) {
				bad("%s: expose.node %d outside NodePort range 30000-32767", p, e.Node)
			}
			if e.Protocol != "" && e.Protocol != "tcp" && e.Protocol != "udp" {
				bad("%s: expose.protocol must be tcp or udp", p)
			}
		}
		for _, q := range []struct{ key, val string }{
			{"cpu", svc.Resources.CPU}, {"cpu-max", svc.Resources.CPUMax},
			{"memory", svc.Resources.Memory}, {"memory-max", svc.Resources.MemoryMax},
		} {
			if q.val == "" {
				continue
			}
			if _, err := resource.ParseQuantity(q.val); err != nil {
				bad("%s: resources.%s: invalid quantity %q", p, q.key, q.val)
			}
		}
		if svc.Replicas != nil && *svc.Replicas > 1 && svc.IsStateful() {
			// Per-replica volumes are what make this safe: each replica
			// claims its own PVC instead of racing for one (issue #36).
			for _, vol := range sortedKeys(svc.Volumes) {
				v, ok := app.Volumes[vol]
				if !ok {
					continue // reported below as undeclared
				}
				if !v.PerReplica {
					bad("%s: replicas > 1 needs volume %q to set per-replica: true (one claim cannot be shared by several replicas)", p, vol)
				}
			}
			if len(svc.Volumes) == 0 {
				bad("%s: replicas > 1 with stateful: true is not supported", p)
			}
		}
		for vol := range svc.Volumes {
			if _, ok := app.Volumes[vol]; !ok {
				bad("%s: volume %q is not declared in the top-level volumes: block", p, vol)
			}
		}
		if svc.Health != nil && svc.Health.Path == "" && len(svc.Health.Command) == 0 {
			bad("%s: health needs path (HTTP probe) or command (exec probe)", p)
		}
		if svc.Health != nil && svc.Health.Path != "" && len(svc.Health.Command) > 0 {
			bad("%s: health.path and health.command are mutually exclusive", p)
		}
		for vol, vm := range svc.Volumes {
			if vm.Path == "" {
				bad("%s: volume %s needs a mount path", p, vol)
			}
		}
		for mount, f := range svc.Files {
			if !strings.HasPrefix(mount, "/") {
				bad("%s: files key %q must be an absolute mount path", p, mount)
			}
			if (f.Path == "") == (f.From == "") {
				bad("%s: files %s needs exactly one of a local path or from:", p, mount)
			}
		}
		for iname, ic := range svc.Init {
			if !nameRe.MatchString(iname) {
				bad("%s: init %s: name must be lowercase alphanumeric/dashes", p, iname)
			}
			if len(ic.Command) == 0 {
				bad("%s: init %s: command is required", p, iname)
			}
		}
		for scName, sc := range svc.Sidecars {
			if !nameRe.MatchString(scName) {
				bad("%s: sidecar %s: name must be lowercase alphanumeric/dashes", p, scName)
			}
			if (sc.Image == "") == (sc.Build == nil) {
				bad("%s: sidecar %s: needs exactly one of image: or build:", p, scName)
			}
			for vol := range sc.Volumes {
				if _, ok := svc.Volumes[vol]; !ok {
					bad("%s: sidecar %s: volume %q must also be mounted by the service", p, scName, vol)
				}
			}
		}
		if svc.Shm != "" {
			if _, err := resource.ParseQuantity(svc.Shm); err != nil {
				bad("%s: shm: invalid size %q", p, svc.Shm)
			}
		}
		if svc.StopGrace < 0 {
			bad("%s: stop-grace must be positive seconds", p)
		}
		if svc.Health != nil && svc.Health.Grace < 0 {
			bad("%s: health.grace must be positive seconds", p)
		}
		if svc.Health != nil && svc.Health.Timeout < 0 {
			bad("%s: health.timeout must be positive seconds", p)
		}
		if n := svc.Network; n != nil {
			switch n.Egress {
			case "", "restricted", "internal":
			default:
				bad("%s: network.egress must be restricted or internal", p)
			}
			for _, c := range n.Allow {
				if _, _, err := net.ParseCIDR(c); err != nil {
					bad("%s: network.allow: %q is not a CIDR", p, c)
				}
			}
			if n.Host && n.Egress != "" {
				bad("%s: network.host bypasses the pod network; egress policy cannot apply", p)
			}
		}
		if pl := svc.Placement; pl != nil {
			for _, t := range pl.Tolerate {
				switch t.Effect {
				case "", "NoSchedule", "PreferNoSchedule", "NoExecute":
				default:
					bad("%s: placement.tolerate effect %q invalid", p, t.Effect)
				}
			}
		}
		if svc.Security != nil && !validAppArmor(svc.Security.AppArmor) {
			bad("%s: security.apparmor must be runtime-default, unconfined or localhost/<profile>", p)
		}
		for _, iname := range sortedKeys(svc.Init) {
			if ic := svc.Init[iname]; ic.Security != nil && !validAppArmor(ic.Security.AppArmor) {
				bad("%s: init %s security.apparmor must be runtime-default, unconfined or localhost/<profile>", p, iname)
			}
		}
		for _, scName := range sortedKeys(svc.Sidecars) {
			if sc := svc.Sidecars[scName]; sc.Security != nil && !validAppArmor(sc.Security.AppArmor) {
				bad("%s: sidecar %s security.apparmor must be runtime-default, unconfined or localhost/<profile>", p, scName)
			}
		}
		// schedule: volumes are fine (a Job's pod mounts a PVC like any
		// other); http/replicas/expose need a stable identity (issue #35)
		if svc.Schedule != "" {
			if svc.HTTP != nil || svc.Replicas != nil || len(svc.Expose) > 0 {
				bad("%s: schedule is mutually exclusive with http, replicas, and expose", p)
			}
			if len(strings.Fields(svc.Schedule)) != 5 {
				bad("%s: schedule %q is not a 5-field cron expression", p, svc.Schedule)
			}
		}
	}

	for _, name := range sortedKeys(app.Volumes) {
		v := app.Volumes[name]
		if v.Access != "" && v.Access != "rwo" && v.Access != "rwx" {
			bad("volume %s: access must be rwo or rwx", name)
		}
		if v.Size == "" {
			bad("volume %s: size is required", name)
		} else if _, err := resource.ParseQuantity(v.Size); err != nil {
			bad("volume %s: invalid size %q", name, v.Size)
		}
		if v.Backup != nil {
			if len(strings.Fields(v.Backup.Schedule)) != 5 {
				bad("volume %s: backup.schedule %q is not a 5-field cron expression", name, v.Backup.Schedule)
			}
			if v.Backup.Keep < 0 {
				bad("volume %s: backup.keep must be positive", name)
			}
		}
		used := false
		for _, svc := range app.Services {
			if _, ok := svc.Volumes[name]; ok {
				used = true
			}
		}
		if !used {
			bad("volume %s: declared but not mounted by any service", name)
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("invalid jekyo.yaml:\n  - %s", strings.Join(errs, "\n  - "))
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
