package userconfig

import (
	"fmt"
	"math"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/sourceurl"
)

// Decode validates the complete machine schema without filling defaults.
func Decode(path string, raw []byte) (Config, error) {
	var cfg Config
	doc, _, err := parseDoc(path, raw)
	if err != nil {
		return Config{}, err
	}
	if err := doc.Decode(&cfg); err != nil {
		return Config{}, LocateError(path, doc, err)
	}
	return cfg, nil
}

// ValidateConfig validates typed machine settings without echoing credentials.
func ValidateConfig(cfg Config) error {
	for name, p := range cfg.Profiles {
		if strings.TrimSpace(name) == "" {
			return Invalid("profiles", "profile name must not be empty")
		}
		if !validURL(p.Controller.URL) {
			return Invalid("profiles."+name+".controller.url", "expected an HTTP or HTTPS controller URL without credentials")
		}
		if (p.Controller.AdminToken == nil) != (p.Controller.AdminExpiresAt == nil) {
			return Invalid("profiles."+name+".controller.admin_token", "admin_token and admin_expires_at are set together by sparkwing login --admin")
		}
	}
	if cfg.Runner != nil {
		if err := validateRunner(*cfg.Runner); err != nil {
			return err
		}
	}
	if cfg.Admission != nil {
		if err := validateAdmission(*cfg.Admission); err != nil {
			return err
		}
	}
	if cfg.Dashboard != nil && cfg.Dashboard.Address != nil {
		if err := validateDashboardAddress(*cfg.Dashboard.Address); err != nil {
			return err
		}
	}
	if cfg.Dashboard != nil {
		for _, host := range cfg.Dashboard.AllowedHosts {
			if !validDashboardHost(host) {
				return Invalid("dashboard.allowed_hosts", "expected exact DNS names without a scheme, port, path or wildcard; loopback names and IP addresses are refused")
			}
		}
	}
	if cfg.Cache != nil {
		if cfg.Cache.MaxEntries != nil && *cfg.Cache.MaxEntries < 0 {
			return Invalid("cache.max_entries", "must be non-negative")
		}
		if cfg.Cache.MaxBytes != nil {
			if _, err := ParseByteSize(*cfg.Cache.MaxBytes); err != nil {
				return Invalid("cache.max_bytes", fmt.Sprintf("%q is not a non-negative byte size such as 10GiB", *cfg.Cache.MaxBytes))
			}
		}
	}
	if cfg.Debug != nil {
		if err := durationField("debug.pause_timeout", cfg.Debug.PauseTimeout, false); err != nil {
			return err
		}
	}
	if cfg.Machine != nil && cfg.Machine.BoxID != nil && strings.TrimSpace(*cfg.Machine.BoxID) == "" {
		return Invalid("machine.box_id", "must not be empty")
	}
	if cfg.Repos != nil {
		for _, repo := range cfg.Repos.Repos {
			if strings.TrimSpace(repo.Path) == "" {
				return Invalid("repos.repos", "repository path must not be empty")
			}
		}
		for _, path := range cfg.Repos.FallbackPaths {
			if strings.TrimSpace(path) == "" {
				return Invalid("repos.fallback_paths", "path must not be empty")
			}
		}
	}
	if cfg.Run != nil {
		if err := ValidateRunRouting("run.routing", cfg.Run.Routing); err != nil {
			return err
		}
		if err := procenv.ValidateSubmitEnvAllow(cfg.Run.SubmitEnvAllow); err != nil {
			return Invalid("run.submit_env_allow", strings.TrimPrefix(err.Error(), "run.submit_env_allow "))
		}
	}
	return nil
}

// safety: remote browsers use a proxy or SSH forwarding while the dashboard keeps its loopback bind.
// Port 0 lets an isolated home pick a free port instead of contending for the shared default.
func validateDashboardAddress(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	number, portErr := strconv.Atoi(port)
	ip := net.ParseIP(host)
	if err != nil || portErr != nil || number < 0 || number > 65535 || ip == nil || !ip.IsLoopback() {
		return Invalid("dashboard.address", "expected a loopback IP and port such as 127.0.0.1:4343")
	}
	return nil
}

func validDashboardHost(host string) bool {
	host = strings.ToLower(host)
	if len(host) > 253 || !strings.Contains(host, ".") || net.ParseIP(host) != nil || strings.HasSuffix(host, ".localhost") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

func validURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil && u.Fragment == ""
}

func validateRunner(r RunnerConfig) error {
	for _, label := range r.Labels {
		label = strings.TrimSpace(label)
		switch {
		case label == "":
			return Invalid("runner.labels", "labels must not be blank")
		case strings.HasPrefix(label, "sparkwing-"):
			return Invalid("runner.labels", "labels beginning with sparkwing- belong to Sparkwing Cloud; use another prefix for self-hosted, personal or pool runners")
		}
	}
	if r.Controller != nil && !validURL(*r.Controller) {
		return Invalid("runner.controller", "expected an HTTP or HTTPS controller URL without credentials")
	}
	for i, pattern := range r.Repos {
		if _, err := sourceurl.ParseRepoPattern(pattern); err != nil {
			return Invalid("runner.repos", fmt.Sprintf("invalid repository allow-list: entry %d must be a host and path such as github.com/acme/*, with no scheme, user or wildcard host", i+1))
		}
	}
	if r.AcceptWorkingTree != nil && *r.AcceptWorkingTree && len(r.Repos) == 0 {
		return Invalid("runner.accept_working_tree", "requires a repository allow-list")
	}
	if r.MaxConcurrent != nil && *r.MaxConcurrent < 1 {
		return Invalid("runner.max_concurrent", "must be positive")
	}
	if r.SpawnPolicy != nil && *r.SpawnPolicy != "return-to-queue" {
		return Invalid("runner.spawn_policy", "must be return-to-queue")
	}
	for _, field := range []struct {
		key   string
		value *string
	}{{"poll", r.Poll}, {"lease", r.Lease}, {"heartbeat", r.Heartbeat}} {
		if err := durationField("runner."+field.key, field.value, false); err != nil {
			return err
		}
	}
	if r.Lease != nil && r.Heartbeat != nil {
		lease, err := time.ParseDuration(*r.Lease)
		if err != nil {
			return Invalid("runner.lease", "expected a positive duration")
		}
		heartbeat, err := time.ParseDuration(*r.Heartbeat)
		if err != nil {
			return Invalid("runner.heartbeat", "expected a positive duration")
		}
		if err := limits.CheckRenewal(heartbeat, lease); err != nil {
			return Invalid("runner.heartbeat", "two renewals must fit strictly before lease expiry")
		}
	}
	return nil
}

func durationField(key string, value *string, zero bool) error {
	if value == nil {
		return nil
	}
	d, err := time.ParseDuration(*value)
	if err != nil || d < 0 || (!zero && d == 0) {
		if zero {
			return Invalid(key, "expected a non-negative duration")
		}
		return Invalid(key, "expected a positive duration")
	}
	return nil
}

func validateAdmission(a AdmissionConfig) error {
	if a.Mode != nil {
		switch *a.Mode {
		case "off", "auto", "custom":
		case "classic":
			return Invalid("admission.mode", "classic was removed; use auto, or delete this line because auto is the default (see `sparkwing docs migrations`)")
		default:
			return Invalid("admission.mode", "must be off, auto or custom")
		}
	}
	if a.Budget != nil {
		if _, err := ParseBudget(*a.Budget); err != nil {
			return Invalid("admission.budget", err.Error())
		}
	}
	if a.MinCPUShare != nil {
		if _, err := ParseCPUShare(*a.MinCPUShare); err != nil {
			return err
		}
	}
	if a.Custom != nil {
		c := a.Custom
		for class, d := range c.BackfillDelay {
			if !slices.Contains(workloadClasses, class) {
				return unknownClass("admission.custom.backfill_delay." + class)
			}
			if err := durationField("admission.custom.backfill_delay."+class, &d, true); err != nil {
				return err
			}
		}
		for class, w := range c.ClassWeight {
			if !slices.Contains(workloadClasses, class) {
				return unknownClass("admission.custom.class_weight." + class)
			}
			if w < 0 || w > 1000 {
				return Invalid("admission.custom.class_weight."+class, "must be between 0 and 1000")
			}
		}
		if c.InteractiveBurst != nil {
			b := c.InteractiveBurst
			if b.Cores != nil && !inRange(*b.Cores, 0, 4) {
				return Invalid("admission.custom.interactive_burst.cores", "must be between 0 and 4")
			}
			if b.MinSamples != nil && *b.MinSamples < 1 {
				return Invalid("admission.custom.interactive_burst.min_samples", "must be positive")
			}
			if err := durationField("admission.custom.interactive_burst.max_p99", b.MaxP99, true); err != nil {
				return err
			}
		}
	}
	return nil
}

var workloadClasses = []string{"critical", "interactive", "normal", "batch"}

func unknownClass(key string) error {
	return Invalid(key, "unknown workload class; use one of "+strings.Join(workloadClasses, ", "))
}

func inRange(n, min, max float64) bool {
	return !math.IsNaN(n) && !math.IsInf(n, 0) && n >= min && n <= max
}
