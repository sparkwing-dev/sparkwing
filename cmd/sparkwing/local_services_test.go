package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/crontimer"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/internal/wingd/localcontroller"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
	"github.com/sparkwing-dev/sparkwing/sparkwing/testsupport/testhome"
)

func TestLocalServicesRejectInvalidAdmissionBeforeConstruction(t *testing.T) {
	for _, body := range []string{"admission:\n  mode: broken\n", "admission:\n  mode: classic\n", "admission:\n  budget: broken\n"} {
		t.Run(body, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SPARKWING_CONFIG", path)
			services, err := resolveLocalServicesAt(t.Context(), t.TempDir())
			if err == nil || !strings.Contains(err.Error(), "admission") || services.runtime != nil {
				t.Fatalf("invalid admission constructed runtime: %v, %v", services.runtime, err)
			}
		})
	}
}

func TestLocalRuntimeConstructionRetainsAdmissionPolicyAndBudget(t *testing.T) {
	for _, mode := range []string{"off", "auto", "custom"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			body := "admission:\n  budget: 50%,ignore-external\n  mode: " + mode + "\n"
			if mode == "custom" {
				body += "  custom:\n    class_weight: {batch: 37}\n    aging_every: 5\n"
			}
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SPARKWING_CONFIG", path)
			home := t.TempDir()
			config, err := resolveLocalRuntimeConfig(home)
			if err != nil {
				t.Fatal(err)
			}
			got := config.Admission
			if got.Home != home || got.AdmissionPolicy == nil || string(got.AdmissionPolicy.Mode) != mode || got.Budget.CoresFraction != .5 || !got.Budget.IgnoreExternal || got.BudgetSource != wingwire.BudgetSourceConfig || got.BudgetOrigin != path+" admission.budget" {
				t.Fatalf("lost admission configuration: %+v", got)
			}
			if (mode == "custom") && (got.AdmissionPolicy.Scheduling.ClassWeight["batch"] != 37 || got.AdmissionPolicy.Scheduling.AgingEvery != 5) {
				t.Fatalf("lost custom admission policy: %+v", got.AdmissionPolicy.Scheduling)
			}
		})
	}
}

func localServicesFixture(t testing.TB, home string) (wingd.LocalRuntimeConfig, crontimer.Host) {
	t.Helper()
	userHome := t.TempDir()
	config := wingd.LocalRuntimeConfig{
		Admission: wingd.Config{Home: home},
		Open: func(context.Context, string) (wingd.LocalController, error) {
			t.Fatal("composition opened the controller before election")
			return nil, errors.New("unexpected controller open")
		},
	}
	host := crontimer.Host{
		GOOS: runtime.GOOS, Home: userHome,
		ConfigHome: filepath.Join(userHome, ".config"), SparkwingHome: home,
		Binary: filepath.Join(userHome, "sparkwing"), Version: "test",
	}
	return config, host
}

func TestLocalServicesComposeRuntimeUnitsAndPrivateLogs(t *testing.T) {
	home := t.TempDir()
	config, host := localServicesFixture(t, home)
	services, err := composeLocalServices(t.Context(), config, host)
	if err != nil {
		t.Fatal(err)
	}
	if services.runtime == nil || services.lifecycle == nil || services.units == nil || services.options.Home != home || services.options.Executable != host.Binary || services.options.Version != host.Version {
		t.Fatalf("incomplete local services: %+v", services.options)
	}
	status, err := services.runtime.Status(t.Context())
	if err != nil || status.Running || status.PID != 0 {
		t.Fatalf("composition started an owner: %+v %v", status, err)
	}
	log, err := wingd.LogPath(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(log), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, []byte("owned controller log"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := services.openLog(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(file)
	if err := errors.Join(err, file.Close()); err != nil || string(data) != "owned controller log" {
		t.Fatalf("log = %q, error = %v", data, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if file, err := services.openLog(ctx); file != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled log open = %v, %v", file, err)
	}
}

func TestProductionLocalControllerReconcilesAndServesSharedHandlers(t *testing.T) {
	t.Setenv("SPARKWING_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	t.Setenv("SPARKWING_SECRETS_KEY_FILE", filepath.Join(t.TempDir(), "secrets.key"))
	owner, err := openLocalController(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := owner.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := owner.Ready(); err == nil {
		t.Fatal("production controller was ready before reconciliation")
	}
	activity, err := owner.Reconcile(t.Context())
	if err != nil || activity != (wingd.LocalActivity{}) {
		t.Fatalf("empty-home reconciliation: %+v: %v", activity, err)
	}
	if err := owner.Ready(); err != nil {
		t.Fatal(err)
	}
	for _, handler := range []struct {
		name string
		path string
	}{
		{"API", "/api/v1/auth/whoami"},
		{"dashboard", "/sparkwing-runtime.js"},
		{"shell", "/sparkwing-runtime.js"},
	} {
		response := httptest.NewRecorder()
		h := owner.HTTP().API
		want := 401
		switch handler.name {
		case "dashboard":
			h, want = owner.HTTP().Dashboard, 200
		case "shell":
			h, want = owner.HTTP().Shell, 200
		}
		h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, handler.path, nil))
		if response.Code != want {
			t.Fatalf("%s: HTTP %d: %s", handler.name, response.Code, response.Body)
		}
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	if err := owner.Ready(); err == nil {
		t.Fatal("closed production controller remained ready")
	}
}

func TestProductionLocalSchedulesShareCapturedControllerHome(t *testing.T) {
	t.Setenv("SPARKWING_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	home := t.TempDir()
	services, err := resolveLocalScheduleServices(t.Context(), home)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateLocalSchedules(services); err != nil {
		t.Fatal(err)
	}
	if services.options.Home != home || services.units == nil || services.installTimer == nil || services.uninstallTimer == nil {
		t.Fatal("local schedules lost controller or native timer bindings")
	}
	if _, err := os.Stat(filepath.Join(home, "state.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("schedule factory opened a writing store: %v", err)
	}
	foreign := services.options
	foreign.Home = t.TempDir()
	if err := services.installTimer(t.Context(), foreign); err == nil {
		t.Fatal("native timer accepted a different controller home")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := services.installTimer(ctx, services.options); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled timer install: %v", err)
	}
	if err := services.uninstallTimer(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled timer removal: %v", err)
	}
}

func TestProductionLocalQueueBindsRunnerPolicy(t *testing.T) {
	t.Setenv("SPARKWING_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	t.Setenv("SPARKWING_SECRETS_KEY_FILE", filepath.Join(t.TempDir(), "secrets.key"))
	var runner func(context.Context, wingd.LocalReports) error
	owner, err := (localcontroller.Config{Bind: func(ctx context.Context, binding localcontroller.Binding) (localcontroller.Services, error) {
		services, err := bindLocalController(ctx, binding)
		if err == nil {
			policy, ok := binding.Controller.RunnerPolicy.(*controller.SignedRunnerAdmission)
			if !ok || policy.Resolver == nil || policy.Resolver == binding.Controller.VersionPolicy.Resolver || binding.Controller.LocalRunnerPolicy != binding.Controller.VersionPolicy {
				t.Fatal("local and controller runner policy bindings are incomplete")
			}
		}
		if services.SealPlaintext == nil {
			t.Fatal("local daemon has no startup sealing worker")
		}
		runner = services.Runner
		return services, err
	}}).Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := owner.Close(); err != nil {
			t.Error(err)
		}
	}()
	if runner == nil {
		t.Fatal("local queue has no runner binding")
	}
}

func TestProductionLocalQueueChecksVersionWithoutNetwork(t *testing.T) {
	t.Setenv("SPARKWING_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	t.Setenv("SPARKWING_SECRETS_KEY_FILE", filepath.Join(t.TempDir(), "secrets.key"))
	home := t.TempDir()
	requests := 0
	transport := &http.Client{Transport: queueHostTransport(func(*http.Request) (*http.Response, error) {
		requests++
		return nil, errors.New("network denied")
	})}
	var policy controller.RunnerAdmissionPolicy
	var handler http.Handler
	owner, err := (localcontroller.Config{Bind: func(ctx context.Context, binding localcontroller.Binding) (localcontroller.Services, error) {
		services, err := bindLocalController(ctx, binding)
		if err != nil {
			return services, err
		}
		strict, err := engine.NewResolver(engine.Config{BuildVersion: "v1.2.3", CacheDirectory: filepath.Join(home, "engines"), HTTPClient: transport})
		if err != nil {
			return services, err
		}
		local, err := engine.NewResolver(engine.Config{BuildVersion: "v1.2.3", CacheDirectory: filepath.Join(home, "engines"), HTTPClient: transport, LocalOnly: true})
		if err != nil {
			return services, err
		}
		binding.Controller.RunnerPolicy = &controller.SignedRunnerAdmission{Resolver: strict}
		binding.Controller.LocalRunnerPolicy = &controller.SignedEngineVersionPolicy{Resolver: local}
		policy = binding.Controller.LocalRunnerPolicy
		subject, err := wingd.CurrentLocalSubject()
		if err != nil {
			return services, err
		}
		handler = controller.New(binding.Store, nil).WithEngineController(binding.Controller).WithPeerIdentity(func(*http.Request) capability.Subject {
			return capability.Subject{Kind: capability.SubjectLocal, ID: subject}
		}).Handler()
		return services, nil
	}}).Open(t.Context(), home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := owner.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := policy.CheckRunner(t.Context(), "v1.2.3"); err != nil {
		t.Fatal(err)
	}
	options := client.EngineOptions{URL: "http://controller", HTTP: &http.Client{Transport: queueHostTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Result(), nil
	})}}
	tokens, err := client.NewTokenManager(options, false)
	if err != nil {
		t.Fatal(err)
	}
	credential, err := tokens.CreateToken(t.Context(), controllerwire.TokenCreate{Scopes: []capability.Grant{capability.TriggersClaim, capability.NodesClaim}})
	if err != nil {
		t.Fatal(err)
	}
	options.Bearer = func(context.Context) (string, error) { return credential.Token, nil }
	queue, err := client.NewEngineClient(options)
	if err != nil {
		t.Fatal(err)
	}
	response, err := queue.Claim(t.Context(), controllerwire.ClaimRequest{RunnerVersion: "v1.2.3", Kinds: []capability.UnitKind{capability.UnitTrigger, capability.UnitNode}})
	if err != nil || response.Claim != nil {
		t.Fatalf("empty local queue: %+v: %v", response, err)
	}
	if _, err := tokens.RevokeToken(t.Context(), credential.Metadata.Prefix); err != nil {
		t.Fatal(err)
	}
	if requests != 0 {
		t.Fatalf("local queue made %d network requests", requests)
	}
}

func FuzzLocalServicesKeepOneCapturedHome(f *testing.F) {
	f.Add("controller", "controller")
	f.Add("controller", "other")
	f.Add("../controller", "\x00other")
	f.Fuzz(func(t *testing.T, runtimeName, unitName string) {
		root := t.TempDir()
		home := func(name string) string {
			hash := sha256.Sum256([]byte(name))
			return filepath.Join(root, hex.EncodeToString(hash[:]))
		}
		config, host := localServicesFixture(t, home(runtimeName))
		host.SparkwingHome = home(unitName)
		services, err := composeLocalServices(t.Context(), config, host)
		if runtimeName != unitName {
			if err == nil || services.runtime != nil || services.lifecycle != nil {
				t.Fatal("composed runtime and units across homes")
			}
			return
		}
		if err != nil || services.options.Home != host.SparkwingHome {
			t.Fatalf("lost captured home: %q %v", services.options.Home, err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := services.runtime.Run(ctx, wingd.LocalStartOptions{Home: home(unitName + "other"), Version: "test"}); err == nil {
			t.Fatal("bound runtime accepted a different start home")
		}
	})
}

// The console's Queue and Capacity panels read these daemon fields through the local controller.
func TestProductionLocalQueueReportsTheMachineAdmissionDaemon(t *testing.T) {
	home := t.TempDir()
	queue, err := client.NewQueueManager(productionLocalPolicyClientAt(t, home))
	if err != nil {
		t.Fatal(err)
	}
	absent, err := queue.ReadQueue(t.Context())
	if err != nil {
		t.Fatalf("queue without a daemon: %v", err)
	}
	if absent.DaemonVersion != "" || absent.DaemonUptimeMS != 0 || len(absent.Resources) != 0 {
		t.Fatalf("queue without a daemon reported host state: %+v", absent)
	}

	daemon, err := wingd.New(wingd.Config{Home: home, Version: "v1.2.3"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- daemon.Run(ctx) }()
	select {
	case err := <-done:
		stop()
		t.Fatal(err)
	case <-daemon.Ready():
	}
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	live, err := queue.ReadQueue(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if live.DaemonVersion != "v1.2.3" {
		t.Errorf("daemon version = %q, want the running daemon's v1.2.3", live.DaemonVersion)
	}
	keys := map[string]bool{}
	for _, r := range live.Resources {
		keys[r.Key] = r.Capacity > 0
	}
	if !keys["cores"] || !keys["memory"] {
		t.Errorf("host resources = %+v, want the daemon's cores and memory capacity", live.Resources)
	}
}

// safety: incomplete HTTP responses must return before the browser's ten-second abort.
func TestProductionLocalQueueRefusesASilentDaemonPromptly(t *testing.T) {
	// perf: every read waits out the production bound, so the reads share one wait.
	var reads []func() error
	for _, silence := range []string{"before headers", "after headers", "after probe"} {
		home := t.TempDir()
		queue, err := client.NewQueueManager(productionLocalPolicyClientAt(t, home))
		if err != nil {
			t.Fatal(err)
		}
		sock, err := wingd.EnsureSocketPath(home)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
			t.Fatal(err)
		}
		listener, err := net.Listen("unix", wingd.APISocketBeside(sock))
		if err != nil {
			t.Fatal(err)
		}
		release := make(chan struct{})
		answered := make(chan struct{}, 1)
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if silence == "after probe" && r.URL.Path == "/api/v1/local/controller/probe" {
				if err := json.NewEncoder(w).Encode(wingwire.HelloAck{ProtocolMajor: wingd.ProtocolMajor, BinaryVersion: installedVersion(), BuildIdentity: wingwire.BuildIdentity}); err != nil {
					t.Error(err)
				}
				return
			}
			if silence == "after headers" {
				w.Header().Set("Content-Length", "2")
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
			}
			select {
			case answered <- struct{}{}:
			default:
			}
			<-release
		})}
		done := make(chan error, 1)
		go func() { done <- server.Serve(listener) }()
		t.Cleanup(func() {
			_ = server.Close()
			close(release)
			if err := <-done; !errors.Is(err, http.ErrServerClosed) {
				t.Error(err)
			}
		})

		reads = append(reads, func() error {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, err := queue.ReadQueue(ctx)
			var failure *apierr.Error
			if !errors.As(err, &failure) || failure.Code != hosterr.Unavailable || !strings.Contains(failure.Message, "did not answer") {
				return errors.Join(fmt.Errorf("daemon silent %s: want the public unavailable refusal", silence), err)
			}
			select {
			case <-answered:
				return nil
			default:
				return fmt.Errorf("daemon silent %s: it never received an HTTP request", silence)
			}
		})
	}
	refusals := make(chan error, len(reads))
	for _, read := range reads {
		go func() { refusals <- read() }()
	}
	for range reads {
		if err := <-refusals; err != nil {
			t.Error(err)
		}
	}
}

func TestManagedControllerDefinitionKeepsPathsWithoutInlineSecrets(t *testing.T) {
	user := t.TempDir()
	t.Setenv("HOME", user)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(user, "config"))
	t.Setenv("SPARKWING_CONFIG", filepath.Join(user, "selected.yaml"))
	t.Setenv("SPARKWING_SECRETS_KEY_FILE", filepath.Join(user, "selected.key"))
	secret := "private-inline-key-must-not-reach-a-service-file"
	t.Setenv("SPARKWING_SECRETS_KEY", secret)
	t.Setenv("SPARKWING_SECRETS_PREVIOUS_KEY", secret+"-previous")
	host, err := localServiceHost(filepath.Join(user, "state"))
	if err != nil {
		t.Fatal(err)
	}
	for _, goos := range []string{"linux", "darwin"} {
		t.Run(goos, func(t *testing.T) {
			host.GOOS = goos
			host.Exec = func(_ context.Context, name string, args ...string) (string, error) {
				if name == "launchctl" && args[0] == "print" {
					return "Could not find service", errors.New("not registered")
				}
				return "", nil
			}
			manager, err := wingd.NewManagedUnitManager(host)
			if err != nil {
				t.Fatal(err)
			}
			if err := manager.InstallController(t.Context(), wingd.LocalStartOptions{Home: host.SparkwingHome, Executable: host.Binary, Version: "v0.1.0"}); err != nil {
				t.Fatal(err)
			}
			units, err := manager.Inspect(t.Context())
			if err != nil || len(units) != 1 {
				t.Fatalf("units: %v, %v", units, err)
			}
			if !strings.HasPrefix(units[0].Name, user+string(filepath.Separator)) {
				t.Fatalf("service definition written to %s, outside the test home %s", units[0].Name, user)
			}
			body, err := os.ReadFile(units[0].Name)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(body), secret) || !strings.Contains(string(body), "selected.key") || !strings.Contains(string(body), "selected.yaml") {
				t.Fatal("service definition lost paths or retained an inline key")
			}
			info, err := os.Stat(units[0].Name)
			if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
				t.Fatalf("service file permissions: %v, %v", info, err)
			}
		})
	}
}

func TestManagedControllerPinsTheSelectedHomeKey(t *testing.T) {
	user := t.TempDir()
	testhome.Set(t, user)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(user, "config"))
	t.Setenv("SPARKWING_SECRETS_KEY_FILE", "")
	t.Setenv("SPARKWING_HOME", filepath.Join(user, "ambient-home"))
	home := filepath.Join(user, "selected-home")
	host, err := localServiceHost(home)
	if err != nil {
		t.Fatal(err)
	}
	if got := host.Env["SPARKWING_SECRETS_KEY_FILE"]; got != filepath.Join(home, "secrets.key") {
		t.Fatalf("service selected key %q for home %q", got, home)
	}
}
