package charts

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sparkwing-dev/sparkwing/pkg/testsupport/testenv"
)

func TestFullChartVersion(t *testing.T) {
	data, err := os.ReadFile("sparkwing-full/Chart.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var chart struct {
		Version string `yaml:"version"`
	}
	if err := yaml.Unmarshal(data, &chart); err != nil {
		t.Fatal(err)
	}
	if chart.Version != "0.4.4" {
		t.Fatalf("full chart version = %q, want 0.4.4", chart.Version)
	}
}

// safety: a value under "image" or "*Image" is a whole reference, or a map that
// splits it into repository, tag and digest. The charts default the split form
// to no repository, so a repository there is a default image and needs a digest.
func chartDefaultImages(value any) []string {
	var images []string
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			images = append(images, chartDefaultImages(item)...)
		}
	case map[string]any:
		for key, child := range value {
			if key == "image" || strings.HasSuffix(key, "Image") {
				switch child := child.(type) {
				case string:
					if child != "" {
						images = append(images, child)
					}
				case map[string]any:
					if repository, _ := child["repository"].(string); repository != "" {
						images = append(images, fmt.Sprintf("%s:%v@%v", repository, child["tag"], child["digest"]))
					}
				}
			}
			images = append(images, chartDefaultImages(child)...)
		}
	}
	return images
}

func TestChartDefaultImagesReadsEveryForm(t *testing.T) {
	for name, test := range map[string]struct {
		values string
		want   []string
	}{
		"trailing comment":     {"image: pause:3.10 # mutable", []string{"pause:3.10"}},
		"suffixed key":         {"jobImage: alpine:3", []string{"alpine:3"}},
		"list item":            {"sidecars:\n  - image: busybox:1", []string{"busybox:1"}},
		"nested map":           {"a: {b: {image: busybox:1}}", []string{"busybox:1"}},
		"split fields":         {"image: {repository: r/job, tag: 1.2, digest: 'sha256:a'}", []string{"r/job:1.2@sha256:a"}},
		"split without digest": {"image: {repository: r/job, tag: 1.2}", []string{"r/job:1.2@<nil>"}},
		"no default":           {"image: {pullPolicy: Always}\njobImage: {}\ndockerImage: ''", nil},
		"other image keys":     {"imagePullPolicy: Always\nimagePullSecrets: [{name: a}]", nil},
	} {
		t.Run(name, func(t *testing.T) {
			var values any
			if err := yaml.Unmarshal([]byte(test.values), &values); err != nil {
				t.Fatal(err)
			}
			if got := chartDefaultImages(values); !slices.Equal(got, test.want) {
				t.Errorf("images = %q, want %q", got, test.want)
			}
		})
	}
}

func TestChartDefaultImagesArePinnedByDigest(t *testing.T) {
	files, err := filepath.Glob("*/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	pinned := regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
	found := 0
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var values any
		if err := yaml.Unmarshal(data, &values); err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		for _, image := range chartDefaultImages(values) {
			found++
			if !pinned.MatchString(image) {
				t.Errorf("%s: default image %s is not pinned by digest", file, image)
			}
		}
	}
	if found == 0 {
		t.Fatal("no chart names a default image, so this guard checks nothing")
	}
}

func tokenSecretDefaults(chart string) []string {
	prefix := ""
	var controller []string
	if strings.Contains(chart, "sparkwing-full") {
		prefix = "sparkwing-runner-bundle."
		controller = []string{"controller.image.repository=registry.example/controller", "controller.image.tag=test", "controller.externalURL=https://sparkwing.example.com"}
	}
	return append(controller,
		prefix+"controller.tokenSecret.name=sparkwing-token",
		prefix+"runner.image.repository=registry.example/runner",
		prefix+"runner.image.tag=test",
	)
}

func helmArgs(chart, release string, sets []string, extra ...string) []string {
	args := append([]string{"template", release, chart}, extra...)
	for _, s := range append(tokenSecretDefaults(chart), sets...) {
		args = append(args, "--set", s)
	}
	return args
}

func helmRender(t *testing.T, chart, showOnly, release string, sets ...string) string {
	t.Helper()
	helm := testenv.Tool(t, "helm")
	args := helmArgs(chart, release, sets, "--show-only", showOnly)
	out, err := exec.Command(helm, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("helm %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func helmRenderInNamespace(t *testing.T, chart, showOnly, release, namespace string, sets ...string) string {
	t.Helper()
	helm := testenv.Tool(t, "helm")
	args := helmArgs(chart, release, sets, "--namespace", namespace, "--show-only", showOnly)
	out, err := exec.Command(helm, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("helm %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func helmRenderAll(t *testing.T, chart, release, namespace string, sets ...string) string {
	t.Helper()
	helm := testenv.Tool(t, "helm")
	args := helmArgs(chart, release, sets, "--namespace", namespace)
	out, err := exec.Command(helm, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("helm %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func helmRenderError(t *testing.T, chart, release string, sets ...string) string {
	t.Helper()
	helm := testenv.Tool(t, "helm")
	args := helmArgs(chart, release, sets)
	out, err := exec.Command(helm, args...).CombinedOutput()
	if err == nil {
		t.Fatalf("helm %s succeeded, want an actionable render failure", strings.Join(args, " "))
	}
	return string(out)
}

func helmRenderErrorSetString(t *testing.T, chart, release string, setStrings ...string) string {
	t.Helper()
	helm := testenv.Tool(t, "helm")
	args := helmArgs(chart, release, nil)
	for _, s := range setStrings {
		args = append(args, "--set-string", s)
	}
	out, err := exec.Command(helm, args...).CombinedOutput()
	if err == nil {
		t.Fatalf("helm %s succeeded, want an actionable render failure", strings.Join(args, " "))
	}
	return string(out)
}

func helmTemplate(t *testing.T, release string, sets ...string) string {
	t.Helper()
	return helmRender(t, "./sparkwing-full", "templates/controller-deployment.yaml", release, sets...)
}

func containerArgs(t *testing.T, rendered string) []string {
	t.Helper()
	var args []string
	inArgs := false
	for _, line := range strings.Split(rendered, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "args:":
			inArgs = true
		case inArgs && strings.HasPrefix(trimmed, "- "):
			args = append(args, strings.Trim(strings.TrimPrefix(trimmed, "- "), `"`))
		case inArgs && trimmed != "":
			inArgs = false
		}
	}
	if len(args) == 0 {
		t.Fatalf("no container args in the rendered Deployment:\n%s", rendered)
	}
	return args
}

func hasFlag(args []string, prefix string) (string, bool) {
	for _, a := range args {
		if strings.HasPrefix(a, prefix) {
			return a, true
		}
	}
	return "", false
}

func TestControllerMetricsPortMovesMetricsOffTheAPIPort(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 1.0s of real work; the fast class runs under -short")
	}
	render := func(sets ...string) string {
		return helmRender(t, "./sparkwing-full",
			"templates/controller-deployment.yaml", "sparkwing", sets...)
	}

	byDefault := render()
	if got, ok := hasFlag(containerArgs(t, byDefault), "--metrics-addr="); ok {
		t.Fatalf("default metrics flag = %q, want none", got)
	}
	if strings.Contains(byDefault, "name: metrics") {
		t.Fatalf("default Deployment exposes a metrics port:\n%s", byDefault)
	}

	configured := render("controller.metricsPort=9090")
	got, ok := hasFlag(containerArgs(t, configured), "--metrics-addr=")
	if !ok || got != "--metrics-addr=:9090" {
		t.Fatalf("metrics flag = %q, want --metrics-addr=:9090", got)
	}
	if !strings.Contains(configured, "containerPort: 9090") {
		t.Fatalf("configured Deployment exposes no metrics container port:\n%s", configured)
	}

	service := helmRender(t, "./sparkwing-full",
		"templates/controller-service.yaml", "sparkwing", "controller.metricsPort=9090")
	if strings.Contains(service, "9090") {
		t.Fatalf("controller Service publishes the metrics port:\n%s", service)
	}
}

type renderedEnvVar struct {
	Name      string                  `yaml:"name"`
	Value     string                  `yaml:"value"`
	ValueFrom *renderedEnvValueSource `yaml:"valueFrom"`
}

type renderedEnvValueSource struct {
	SecretKeyRef *renderedSecretKeyRef `yaml:"secretKeyRef"`
}

type renderedSecretKeyRef struct {
	Name     string `yaml:"name"`
	Key      string `yaml:"key"`
	Optional *bool  `yaml:"optional"`
}

type renderedCapabilities struct {
	Add  []string `yaml:"add"`
	Drop []string `yaml:"drop"`
}

type renderedSeccompProfile struct {
	Type string `yaml:"type"`
}

type renderedSecurityContext struct {
	RunAsNonRoot             *bool                   `yaml:"runAsNonRoot"`
	RunAsUser                *int64                  `yaml:"runAsUser"`
	RunAsGroup               *int64                  `yaml:"runAsGroup"`
	AllowPrivilegeEscalation *bool                   `yaml:"allowPrivilegeEscalation"`
	ReadOnlyRootFilesystem   *bool                   `yaml:"readOnlyRootFilesystem"`
	SeccompProfile           *renderedSeccompProfile `yaml:"seccompProfile"`
	Capabilities             renderedCapabilities    `yaml:"capabilities"`
}

type renderedVolumeMount struct {
	Name      string `yaml:"name"`
	MountPath string `yaml:"mountPath"`
	SubPath   string `yaml:"subPath"`
	ReadOnly  bool   `yaml:"readOnly"`
}

type renderedVolume struct {
	Name     string         `yaml:"name"`
	EmptyDir map[string]any `yaml:"emptyDir"`
	Secret   *struct {
		SecretName string `yaml:"secretName"`
	} `yaml:"secret"`
	PersistentVolumeClaim *struct {
		ClaimName string `yaml:"claimName"`
	} `yaml:"persistentVolumeClaim"`
	Projected *struct {
		Sources []struct {
			Secret *struct {
				Name  string `yaml:"name"`
				Items []struct {
					Key  string `yaml:"key"`
					Path string `yaml:"path"`
				} `yaml:"items"`
			} `yaml:"secret"`
		} `yaml:"sources"`
	} `yaml:"projected"`
}

func credentialRef(t *testing.T, rendered, file string) *renderedSecretKeyRef {
	t.Helper()
	for _, volume := range deploymentDocument(t, rendered).Spec.Template.Spec.Volumes {
		if volume.Name != "credentials" || volume.Projected == nil {
			continue
		}
		for _, source := range volume.Projected.Sources {
			if source.Secret == nil {
				continue
			}
			for _, item := range source.Secret.Items {
				if item.Path == file {
					return &renderedSecretKeyRef{Name: source.Secret.Name, Key: item.Key}
				}
			}
		}
	}
	return nil
}

type renderedClaim struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name        string            `yaml:"name"`
		Annotations map[string]string `yaml:"annotations"`
	} `yaml:"metadata"`
	Spec struct {
		AccessModes      []string `yaml:"accessModes"`
		StorageClassName string   `yaml:"storageClassName"`
		Resources        struct {
			Requests struct {
				Storage string `yaml:"storage"`
			} `yaml:"requests"`
		} `yaml:"resources"`
	} `yaml:"spec"`
}

func claimDocument(t *testing.T, rendered string) renderedClaim {
	t.Helper()
	var doc renderedClaim
	dec := yaml.NewDecoder(strings.NewReader(rendered))
	for {
		if err := dec.Decode(&doc); err != nil {
			t.Fatalf("no PersistentVolumeClaim in the rendered output (%v):\n%s", err, rendered)
		}
		if doc.Kind == "PersistentVolumeClaim" {
			return doc
		}
	}
}

func claimVolume(volumes []renderedVolume, name string) string {
	for _, volume := range volumes {
		if volume.Name == name && volume.PersistentVolumeClaim != nil {
			return volume.PersistentVolumeClaim.ClaimName
		}
	}
	return ""
}

type renderedContainer struct {
	Name            string                  `yaml:"name"`
	Image           string                  `yaml:"image"`
	Command         []string                `yaml:"command"`
	Args            []string                `yaml:"args"`
	Env             []renderedEnvVar        `yaml:"env"`
	Ports           []renderedContainerPort `yaml:"ports"`
	SecurityContext renderedSecurityContext `yaml:"securityContext"`
	VolumeMounts    []renderedVolumeMount   `yaml:"volumeMounts"`
}

type renderedContainerPort struct {
	Name          string `yaml:"name"`
	ContainerPort int    `yaml:"containerPort"`
}

type renderedDeployment struct {
	Kind string `yaml:"kind"`
	Spec struct {
		Template struct {
			Spec struct {
				SecurityContext              renderedSecurityContext `yaml:"securityContext"`
				ServiceAccountName           string                  `yaml:"serviceAccountName"`
				AutomountServiceAccountToken *bool                   `yaml:"automountServiceAccountToken"`
				InitContainers               []renderedContainer     `yaml:"initContainers"`
				Containers                   []renderedContainer     `yaml:"containers"`
				Volumes                      []renderedVolume        `yaml:"volumes"`
			} `yaml:"spec"`
		} `yaml:"template"`
	} `yaml:"spec"`
}

type renderedPolicyRule struct {
	ResourceNames []string `yaml:"resourceNames"`
	APIGroups     []string `yaml:"apiGroups"`
	Resources     []string `yaml:"resources"`
	Verbs         []string `yaml:"verbs"`
}

type renderedResource struct {
	Kind                         string `yaml:"kind"`
	AutomountServiceAccountToken *bool  `yaml:"automountServiceAccountToken"`
	Metadata                     struct {
		Name        string            `yaml:"name"`
		Namespace   string            `yaml:"namespace"`
		Labels      map[string]string `yaml:"labels"`
		Annotations map[string]string `yaml:"annotations"`
	} `yaml:"metadata"`
	Rules []renderedPolicyRule `yaml:"rules"`
	Spec  struct {
		Template struct {
			Metadata struct {
				Labels map[string]string `yaml:"labels"`
			} `yaml:"metadata"`
			Spec struct {
				ServiceAccountName           string              `yaml:"serviceAccountName"`
				AutomountServiceAccountToken *bool               `yaml:"automountServiceAccountToken"`
				InitContainers               []renderedContainer `yaml:"initContainers"`
				Containers                   []renderedContainer `yaml:"containers"`
			} `yaml:"spec"`
		} `yaml:"template"`
	} `yaml:"spec"`
}

func renderedResources(t *testing.T, rendered string) []renderedResource {
	t.Helper()
	dec := yaml.NewDecoder(strings.NewReader(rendered))
	var resources []renderedResource
	for {
		var resource renderedResource
		err := dec.Decode(&resource)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("decode rendered resources: %v\n%s", err, rendered)
		}
		if resource.Kind != "" {
			resources = append(resources, resource)
		}
	}
	return resources
}

var dnsLabel = regexp.MustCompile(`^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$`)

func assertValidUniqueResourceNames(t *testing.T, resources []renderedResource) {
	t.Helper()
	seen := map[string]bool{}
	for _, resource := range resources {
		name := resource.Metadata.Name
		if len(name) > 63 || !dnsLabel.MatchString(name) {
			t.Errorf("%s name %q is not a valid DNS label", resource.Kind, name)
		}
		key := resource.Kind + "/" + name
		if seen[key] {
			t.Errorf("rendered duplicate %s", key)
		}
		seen[key] = true
	}
}

func componentResource(t *testing.T, resources []renderedResource, kind, component string) renderedResource {
	t.Helper()
	for _, resource := range resources {
		if resource.Kind == kind && resource.Metadata.Labels["app.kubernetes.io/component"] == component {
			return resource
		}
	}
	t.Fatalf("no %s with component=%s", kind, component)
	return renderedResource{}
}

func resourceContainer(t *testing.T, resource renderedResource) renderedContainer {
	t.Helper()
	containers := resource.Spec.Template.Spec.Containers
	if len(containers) != 1 {
		t.Fatalf("%s/%s containers = %d, want 1", resource.Kind, resource.Metadata.Name, len(containers))
	}
	return containers[0]
}

func runnerContainer(t *testing.T, rendered string) renderedContainer {
	t.Helper()
	doc := deploymentDocument(t, rendered)
	containers := doc.Spec.Template.Spec.Containers
	if len(containers) != 1 {
		t.Fatalf("containers = %d, want 1:\n%s", len(containers), rendered)
	}
	return containers[0]
}

func deploymentDocument(t *testing.T, rendered string) renderedDeployment {
	t.Helper()
	var doc renderedDeployment
	dec := yaml.NewDecoder(strings.NewReader(rendered))
	for {
		if err := dec.Decode(&doc); err != nil {
			t.Fatalf("no Deployment in the rendered output (%v):\n%s", err, rendered)
		}
		if doc.Kind == "Deployment" {
			break
		}
	}
	return doc
}

func TestFullChartPreparesWritableHomesWithoutWeakeningTheRuntime(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.7s of real work; the fast class runs under -short")
	}
	for _, test := range []struct {
		name     string
		template string
		path     string
		volume   string
	}{
		{name: "controller PVC", template: "templates/controller-deployment.yaml", path: "/data", volume: "data"},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc := deploymentDocument(t, helmRender(t, "./sparkwing-full", test.template, "sparkwing"))
			pod := doc.Spec.Template.Spec
			if pod.SecurityContext.RunAsNonRoot == nil || !*pod.SecurityContext.RunAsNonRoot ||
				pod.SecurityContext.RunAsUser == nil || *pod.SecurityContext.RunAsUser != 65534 {
				t.Fatalf("runtime pod security = %+v, want non-root uid 65534", pod.SecurityContext)
			}
			if len(pod.InitContainers) != 1 {
				t.Fatalf("init containers = %d, want one ownership initializer", len(pod.InitContainers))
			}
			init := pod.InitContainers[0]
			if init.Name != "volume-permissions" || !reflect.DeepEqual(init.Command, []string{"/bin/chown"}) ||
				!reflect.DeepEqual(init.Args, []string{"65534:65534", test.path, "/var/lib/sparkwing/credential-epoch"}) {
				t.Fatalf("ownership init = %+v", init)
			}
			if len(pod.Containers) != 1 || init.Image != pod.Containers[0].Image {
				t.Fatalf("ownership image %q does not match runtime image", init.Image)
			}
			security := init.SecurityContext
			if security.RunAsNonRoot == nil || *security.RunAsNonRoot ||
				security.RunAsUser == nil || *security.RunAsUser != 0 ||
				security.RunAsGroup == nil || *security.RunAsGroup != 0 ||
				security.AllowPrivilegeEscalation == nil || *security.AllowPrivilegeEscalation ||
				security.ReadOnlyRootFilesystem == nil || !*security.ReadOnlyRootFilesystem ||
				!reflect.DeepEqual(security.Capabilities.Drop, []string{"ALL"}) ||
				!reflect.DeepEqual(security.Capabilities.Add, []string{"CHOWN"}) {
				t.Fatalf("ownership init security = %+v, want root with CHOWN only", security)
			}
			wantMounts := []renderedVolumeMount{{Name: test.volume, MountPath: test.path}, {Name: "credential-epoch", MountPath: "/var/lib/sparkwing/credential-epoch"}}
			if !reflect.DeepEqual(init.VolumeMounts, wantMounts) {
				t.Fatalf("ownership init mounts = %+v, want %+v", init.VolumeMounts, wantMounts)
			}
		})
	}
}

func TestFullChartVolumePermissionsCanBeDisabled(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.7s of real work; the fast class runs under -short")
	}
	doc := deploymentDocument(t, helmTemplate(t, "sparkwing", "volumePermissions.enabled=false"))
	if len(doc.Spec.Template.Spec.InitContainers) != 0 {
		t.Fatal("controller rendered ownership init with volumePermissions disabled")
	}
}

func TestRunnerBundlePreparesWritableHomeWithoutWeakeningTheRuntime(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	doc := deploymentDocument(t, renderRunner(t))
	pod := doc.Spec.Template.Spec
	if pod.SecurityContext.RunAsNonRoot == nil || !*pod.SecurityContext.RunAsNonRoot ||
		pod.SecurityContext.RunAsUser == nil || *pod.SecurityContext.RunAsUser != 65534 {
		t.Fatalf("runtime pod security = %+v, want non-root uid 65534", pod.SecurityContext)
	}
	if len(pod.InitContainers) != 1 {
		t.Fatalf("init containers = %d, want one ownership initializer", len(pod.InitContainers))
	}
	init := pod.InitContainers[0]
	if init.Name != "volume-permissions" || !reflect.DeepEqual(init.Command, []string{"/bin/chown"}) ||
		!reflect.DeepEqual(init.Args, []string{"65534:65534", "/tmp/sparkwing"}) {
		t.Fatalf("ownership init = %+v", init)
	}
	if len(pod.Containers) != 1 || init.Image != pod.Containers[0].Image {
		t.Fatalf("ownership image %q does not match runtime image", init.Image)
	}
	security := init.SecurityContext
	if security.RunAsNonRoot == nil || *security.RunAsNonRoot ||
		security.RunAsUser == nil || *security.RunAsUser != 0 ||
		security.RunAsGroup == nil || *security.RunAsGroup != 0 ||
		security.AllowPrivilegeEscalation == nil || *security.AllowPrivilegeEscalation ||
		security.ReadOnlyRootFilesystem == nil || !*security.ReadOnlyRootFilesystem ||
		!reflect.DeepEqual(security.Capabilities.Drop, []string{"ALL"}) ||
		!reflect.DeepEqual(security.Capabilities.Add, []string{"CHOWN"}) {
		t.Fatalf("ownership init security = %+v, want root with CHOWN only", security)
	}
	wantMounts := []renderedVolumeMount{{Name: "sparkwing-home", MountPath: "/tmp/sparkwing"}}
	if !reflect.DeepEqual(init.VolumeMounts, wantMounts) {
		t.Fatalf("ownership init mounts = %+v, want %+v", init.VolumeMounts, wantMounts)
	}
}

func TestRunnerBundleVolumePermissionsCanBeDisabled(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	doc := deploymentDocument(t, renderRunner(t, "volumePermissions.enabled=false"))
	if len(doc.Spec.Template.Spec.InitContainers) != 0 {
		t.Fatal("runner rendered ownership init with volumePermissions disabled")
	}
}

func TestFullChartVendorsRunnerVolumePermissions(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.6s of real work; the fast class runs under -short")
	}
	resources := renderedResources(t, helmRenderAll(t, "./sparkwing-full", "sparkwing", "default"))
	runner := componentResource(t, resources, "Deployment", "runner")
	if len(runner.Spec.Template.Spec.InitContainers) != 1 {
		t.Fatalf("vendored runner init containers = %d, want one", len(runner.Spec.Template.Spec.InitContainers))
	}
	init := runner.Spec.Template.Spec.InitContainers[0]
	if init.Name != "volume-permissions" || !reflect.DeepEqual(init.Args, []string{"65534:65534", "/tmp/sparkwing"}) {
		t.Fatalf("vendored runner ownership init = %+v", init)
	}

	resources = renderedResources(t, helmRenderAll(t, "./sparkwing-full", "sparkwing", "default",
		"sparkwing-runner-bundle.volumePermissions.enabled=false"))
	runner = componentResource(t, resources, "Deployment", "runner")
	if len(runner.Spec.Template.Spec.InitContainers) != 0 {
		t.Fatal("vendored runner rendered ownership init with volumePermissions disabled")
	}
}

func runnerEnv(t *testing.T, rendered string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, e := range runnerContainer(t, rendered).Env {
		if _, dup := out[e.Name]; dup {
			t.Errorf("env %q appears twice; K8s rejects duplicate env names", e.Name)
		}
		out[e.Name] = e.Value
	}
	return out
}

func renderRunner(t *testing.T, sets ...string) string {
	t.Helper()
	return helmRender(t, "./sparkwing-runner-bundle", "templates/runner-deployment.yaml", "sparkwing", sets...)
}

func goCachePaths(t *testing.T, container renderedContainer) (string, string) {
	t.Helper()
	var build, mod string
	for _, env := range container.Env {
		switch env.Name {
		case "GOCACHE":
			build = env.Value
		case "GOMODCACHE":
			mod = env.Value
		}
	}
	if build == "" || mod == "" {
		t.Fatalf("runner env = %+v, want GOCACHE and GOMODCACHE", container.Env)
	}
	return build, mod
}

func TestRunnerGoCachesAreEphemeralByDefault(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.7s of real work; the fast class runs under -short")
	}
	rendered := renderRunner(t)
	pod := deploymentDocument(t, rendered).Spec.Template.Spec
	if claim := claimVolume(pod.Volumes, "go-cache"); claim != "" {
		t.Fatalf("default runner mounts Go cache claim %q; persistence is opt-in", claim)
	}
	container := runnerContainer(t, rendered)
	build, mod := goCachePaths(t, container)
	for _, path := range []string{build, mod} {
		for _, mount := range container.VolumeMounts {
			if mount.MountPath == path && mount.Name != "sparkwing-home" {
				t.Errorf("default runner mounts %q from %q, want the Sparkwing home emptyDir", path, mount.Name)
			}
		}
	}
	if _, ok := hasFlag(container.Args, "--warm-module"); ok {
		t.Errorf("default runner args carry a warm list: %v", container.Args)
	}

	for _, resource := range renderedResources(t, helmRenderAll(t, "./sparkwing-runner-bundle", "sparkwing", "default")) {
		if resource.Kind == "PersistentVolumeClaim" && strings.HasSuffix(resource.Metadata.Name, "-runner-gocache") {
			t.Fatalf("default install claims %q; persistence is opt-in", resource.Metadata.Name)
		}
	}
}

func TestRunnerGoCachePersistenceCoversBothCachePaths(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	rendered := renderRunner(t, "runner.goCache.persistence.enabled=true")
	container := runnerContainer(t, rendered)
	build, mod := goCachePaths(t, container)

	wantMounts := []renderedVolumeMount{
		{Name: "go-cache", MountPath: build, SubPath: "gocache"},
		{Name: "go-cache", MountPath: mod, SubPath: "gomodcache"},
	}
	for _, want := range wantMounts {
		if !slices.Contains(container.VolumeMounts, want) {
			t.Errorf("runner mounts = %+v, want %+v", container.VolumeMounts, want)
		}
	}

	pod := deploymentDocument(t, rendered).Spec.Template.Spec
	if got := claimVolume(pod.Volumes, "go-cache"); got != "sparkwing-sparkwing-runner-bundle-runner-gocache" {
		t.Errorf("go-cache volume claim = %q", got)
	}

	if len(pod.InitContainers) != 1 {
		t.Fatalf("init containers = %d, want the ownership initializer", len(pod.InitContainers))
	}
	init := pod.InitContainers[0]
	for _, want := range append([]string{"65534:65534", "/tmp/sparkwing"}, build, mod) {
		if !containsArg(init.Args, want) {
			t.Errorf("ownership init args = %v, want %q; a kubelet-created mount point is owned by root", init.Args, want)
		}
	}
	for _, want := range wantMounts {
		if !slices.Contains(init.VolumeMounts, want) {
			t.Errorf("ownership init mounts = %+v, want %+v", init.VolumeMounts, want)
		}
	}
}

func TestRunnerGoCacheClaimCarriesTheOperatorsStorage(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.4s of real work; the fast class runs under -short")
	}
	claim := claimDocument(t, helmRender(t, "./sparkwing-runner-bundle", "templates/runner-gocache-pvc.yaml", "sparkwing",
		"runner.goCache.persistence.enabled=true",
		"runner.goCache.persistence.size=50Gi",
		"runner.goCache.persistence.storageClassName=efs-sc"))
	if claim.Metadata.Name != "sparkwing-sparkwing-runner-bundle-runner-gocache" {
		t.Errorf("claim name = %q", claim.Metadata.Name)
	}
	if !reflect.DeepEqual(claim.Spec.AccessModes, []string{"ReadWriteMany"}) {
		t.Errorf("claim access modes = %v, want ReadWriteMany for a pool that shares one claim", claim.Spec.AccessModes)
	}
	if claim.Spec.Resources.Requests.Storage != "50Gi" || claim.Spec.StorageClassName != "efs-sc" {
		t.Errorf("claim storage = %+v", claim.Spec)
	}
	if claim.Metadata.Annotations["helm.sh/resource-policy"] != "keep" {
		t.Errorf("claim annotations = %v, want the caches to survive helm uninstall", claim.Metadata.Annotations)
	}
}

func TestRunnerGoCacheTakesAnExistingClaim(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.7s of real work; the fast class runs under -short")
	}
	rendered := helmRenderAll(t, "./sparkwing-runner-bundle", "sparkwing", "default",
		"runner.goCache.persistence.enabled=true",
		"runner.goCache.persistence.existingClaim=team-go-cache")
	resources := renderedResources(t, rendered)
	for _, resource := range resources {
		if resource.Kind == "PersistentVolumeClaim" && strings.HasSuffix(resource.Metadata.Name, "-runner-gocache") {
			t.Fatalf("chart claimed %q beside the operator's own claim", resource.Metadata.Name)
		}
	}
	pod := deploymentDocument(t, helmRender(t, "./sparkwing-runner-bundle", "templates/runner-deployment.yaml", "sparkwing",
		"runner.goCache.persistence.enabled=true",
		"runner.goCache.persistence.existingClaim=team-go-cache")).Spec.Template.Spec
	if got := claimVolume(pod.Volumes, "go-cache"); got != "team-go-cache" {
		t.Errorf("go-cache volume claim = %q, want the operator's claim", got)
	}
}

func TestControllerAboveOneReplicaFailsToRender(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	out := helmRenderError(t, "./sparkwing-full", "sparkwing", "controller.replicas=2")
	for _, want := range []string{"controller.replicas above 1", "one replica is supported with SQLite or PostgreSQL"} {
		if !strings.Contains(out, want) {
			t.Fatalf("render error = %q, want it to name %q", out, want)
		}
	}
}

func TestControllerAtOneReplicaRenders(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.2s of real work; the fast class runs under -short")
	}
	out := helmRender(t, "./sparkwing-full", "templates/controller-deployment.yaml", "sparkwing",
		"controller.replicas=1")
	if !strings.Contains(out, "replicas: 1") {
		t.Fatalf("controller deployment = %q, want one replica", out)
	}
}

func TestRunnerGoCacheAboveOneReplicaRequiresReadWriteMany(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	out := helmRenderError(t, "./sparkwing-runner-bundle", "sparkwing",
		"runner.goCache.persistence.enabled=true",
		"runner.goCache.persistence.accessModes={ReadWriteOnce}")
	if !strings.Contains(out, "needs ReadWriteMany") {
		t.Fatalf("render error = %q, want the access-mode mismatch named", out)
	}
}

func TestRunnerGoCacheOnOneReplicaAcceptsReadWriteOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	claim := claimDocument(t, helmRender(t, "./sparkwing-runner-bundle", "templates/runner-gocache-pvc.yaml", "sparkwing",
		"runner.replicas=1",
		"runner.goCache.persistence.enabled=true",
		"runner.goCache.persistence.accessModes={ReadWriteOnce}"))
	if !reflect.DeepEqual(claim.Spec.AccessModes, []string{"ReadWriteOnce"}) {
		t.Fatalf("claim access modes = %v, want the operator's ReadWriteOnce", claim.Spec.AccessModes)
	}
}

func TestRunnerRejectsRemovedWarmModules(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: chart render")
	}
	for _, chart := range []string{"./sparkwing-runner-bundle", "./sparkwing-full"} {
		prefix := ""
		if chart == "./sparkwing-full" {
			prefix = "sparkwing-runner-bundle."
		}
		for _, value := range []string{"{example.com/pipelines@v1.0.0}", "{}", "false"} {
			t.Run(chart+"/"+value, func(t *testing.T) {
				out := helmRenderError(t, chart, "sparkwing", prefix+"runner.goCache.warmModules="+value)
				if !strings.Contains(out, "runner.goCache.warmModules was removed; unset it") {
					t.Fatalf("render error = %q, want the removed value and remedy named", out)
				}
			})
		}
	}
}

func TestFullChartVendorsTheRunnerGoCache(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	resources := renderedResources(t, helmRenderAll(t, "./sparkwing-full", "sparkwing", "default",
		"sparkwing-runner-bundle.runner.goCache.persistence.enabled=true"))
	runner := componentResource(t, resources, "Deployment", "runner")
	container := resourceContainer(t, runner)
	build, mod := goCachePaths(t, container)
	for _, want := range []renderedVolumeMount{
		{Name: "go-cache", MountPath: build, SubPath: "gocache"},
		{Name: "go-cache", MountPath: mod, SubPath: "gomodcache"},
	} {
		if !slices.Contains(container.VolumeMounts, want) {
			t.Errorf("vendored runner mounts = %+v, want %+v", container.VolumeMounts, want)
		}
	}
	found := false
	for _, resource := range resources {
		if resource.Kind == "PersistentVolumeClaim" && strings.HasSuffix(resource.Metadata.Name, "-runner-gocache") {
			found = true
		}
	}
	if !found {
		t.Error("vendored bundle rendered no Go cache claim")
	}
}

func TestRunnerUsesNoKubernetesDispatchPrivileges(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.5s of real work; the fast class runs under -short")
	}
	args := runnerContainer(t, renderRunner(t)).Args
	for _, arg := range args {
		if strings.HasPrefix(arg, "--trigger-runner") || arg == "--claim-nodes=false" {
			t.Errorf("default runner args include warm execution flag %q", arg)
		}
	}

	resources := renderedResources(t, helmRenderAll(t, "./sparkwing-runner-bundle", "sparkwing", "default"))
	for _, resource := range resources {
		for _, rule := range resource.Rules {
			if reflect.DeepEqual(rule.Resources, []string{"jobs"}) {
				t.Fatalf("default %s/%s grants Job mutation: %+v", resource.Kind, resource.Metadata.Name, rule)
			}
		}
	}
}

func renderController(t *testing.T, sets ...string) renderedContainer {
	t.Helper()
	return runnerContainer(t, renderControllerYAML(t, sets...))
}

func renderControllerYAML(t *testing.T, sets ...string) string {
	t.Helper()
	return helmRender(t, "./sparkwing-full", "templates/controller-deployment.yaml", "sparkwing", sets...)
}

func TestControllerLimitsProfileAndRequestBudgetsReachTheArgs(t *testing.T) {
	if args := renderController(t).Args; containsArg(args, "--limits-profile=cloud") {
		t.Errorf("default controller args carry a limits profile: %v", args)
	}
	args := renderController(t,
		"controller.limitsProfile=cloud",
		"controller.requestsPerTokenMinute=2000",
		"controller.requestsPerMinuteAlarm=5000").Args
	for _, want := range []string{
		"--limits-profile=cloud",
		"--requests-per-token-minute=2000",
		"--requests-per-minute-alarm=5000",
	} {
		if !containsArg(args, want) {
			t.Errorf("controller args = %v, want %q", args, want)
		}
	}
}

func TestControllerSettingsValuesRenderAsFlags(t *testing.T) {
	args := renderController(t, "controller.externalURL=", "controller.dataStore.s3URL=s3://bucket/controller").Args
	for _, flag := range []string{"--external-url=", "--github-app-id=", "--google-client-id=", "--cloudfront-domain="} {
		if arg, ok := hasFlag(args, flag); ok {
			t.Errorf("default controller passes %s", arg)
		}
	}
	args = renderController(t,
		"controller.externalURL=https://sw.example",
		"controller.oauthRedirectURIs=https://sw.example/cb",
		"controller.operatorAccounts=acct-1",
		"controller.github.clientID=Iv1.abc",
		"controller.github.appID=12345",
		"controller.github.appSlug=sparkwing-ci",
		"controller.google.clientID=g-123",
		"controller.email.sender=noreply@sw.example",
		"controller.email.configurationSet=sw-mail",
		"controller.cloudfront.domain=d1.cloudfront.net",
		"controller.cloudfront.keyPairID=K2ABC",
		"controller.extraArgs[0]=--object-store-budget=put:day=20000",
		"controller.extraArgs[1]=--billing-url=https://billing.example").Args
	for _, want := range []string{
		"--external-url=https://sw.example",
		"--oauth-redirect-uris=https://sw.example/cb",
		"--operator-accounts=acct-1",
		"--github-client-id=Iv1.abc",
		"--github-app-id=12345",
		"--github-app-slug=sparkwing-ci",
		"--google-client-id=g-123",
		"--email-sender=noreply@sw.example",
		"--email-configuration-set=sw-mail",
		"--cloudfront-domain=d1.cloudfront.net",
		"--cloudfront-key-pair-id=K2ABC",
		"--object-store-budget=put:day=20000",
		"--billing-url=https://billing.example",
	} {
		if !containsArg(args, want) {
			t.Errorf("controller args = %v, want %q", args, want)
		}
	}
}

func TestControllerNumbersFromAValuesFileRenderWhole(t *testing.T) {
	helm := testenv.Tool(t, "helm")
	values := filepath.Join(t.TempDir(), "values.yaml")
	body := "controller:\n  github:\n    appID: 1234567\n  bucketCeiling:\n    maxBytes: 107374182400\n"
	if err := os.WriteFile(values, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	args := append(helmArgs("./sparkwing-full", "sparkwing", nil, "--show-only", "templates/controller-deployment.yaml"), "-f", values)
	out, err := exec.Command(helm, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, out)
	}
	got := runnerContainer(t, string(out)).Args
	for _, want := range []string{"--github-app-id=1234567", "--max-bucket-bytes=107374182400"} {
		if !containsArg(got, want) {
			t.Errorf("controller args = %v, want %q", got, want)
		}
	}
}

// safety: helm cannot see a Secret's keys, so a credentials bundle stands in
// for a bootstrap token and a current secrets key, and the controller's own
// startup checks decide.
func TestControllerCredentialsBundleSkipsTheChartsKeyChecks(t *testing.T) {
	args := renderController(t,
		"controller.credentialsSecret.name=sparkwing-credentials",
		"controller.secretsPreviousKey.name=sparkwing-old-key").Args
	if !containsArg(args, "--require-auth") || !containsArg(args, "--credentials-dir=/etc/sparkwing/credentials") {
		t.Fatalf("controller args = %v, want --require-auth and the credentials directory", args)
	}
	out := helmRenderError(t, "./sparkwing-full", "sparkwing", "controller.secretsPreviousKey.name=sparkwing-old-key")
	if !strings.Contains(out, "without a current key") {
		t.Fatalf("previous key with no current key and no bundle = %s, want a refusal", out)
	}
}

// safety: --reuse-values carries an older release's values, which have no
// credentialsSecret map at all.
func TestControllerRendersValuesFromBeforeTheCredentialsBundle(t *testing.T) {
	renderController(t, "controller.credentialsSecret=null",
		"controller.bootstrapAdminToken.name=sparkwing-bootstrap-admin")
	if notes := renderNotes(t, "controller.credentialsSecret=null"); !strings.Contains(notes, "/data/secrets.key") {
		t.Errorf("notes for values without credentialsSecret:\n%s", notes)
	}
}

func renderNotes(t *testing.T, sets ...string) string {
	t.Helper()
	return renderChartNotes(t, "sparkwing-full", sets...)
}

func renderChartNotes(t *testing.T, source string, sets ...string) string {
	t.Helper()
	helm := testenv.Tool(t, "helm")
	chart := filepath.Join(t.TempDir(), source)
	if err := os.CopyFS(chart, os.DirFS(source)); err != nil {
		t.Fatal(err)
	}
	notes, err := os.ReadFile(filepath.Join(chart, "templates", "NOTES.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chart, "notes.txt"), notes, 0o600); err != nil {
		t.Fatal(err)
	}
	fixture := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: notes\ndata:\n  notes: |\n{{ tpl (.Files.Get \"notes.txt\") . | indent 4 }}\n"
	if err := os.WriteFile(filepath.Join(chart, "templates", "test-notes.yaml"), []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	args := helmArgs(chart, "sparkwing", sets, "--show-only", "templates/test-notes.yaml")
	out, err := exec.Command(helm, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, out)
	}
	var rendered struct {
		Data map[string]string `yaml:"data"`
	}
	if err := yaml.Unmarshal(out, &rendered); err != nil {
		t.Fatalf("parse rendered notes: %v\n%s", err, out)
	}
	return rendered.Data["notes"]
}

// safety: the notes are the first instructions an operator follows, and an
// SQLite controller's generated key cannot be replaced by a new one once a
// secret is sealed under it.
func TestNotesMatchHowTheControllerKeysItsSecrets(t *testing.T) {
	notes := renderNotes(t)
	for _, want := range []string{"/data/secrets.key", "never from a\nnew key", "secretsPreviousKey", "(umask 077 && kubectl"} {
		if !strings.Contains(notes, want) {
			t.Errorf("SQLite notes lack %q:\n%s", want, notes)
		}
	}
	if strings.Contains(notes, "plaintext") || strings.Contains(notes, "openssl rand") {
		t.Errorf("SQLite notes still describe plaintext storage or a fresh key:\n%s", notes)
	}
	notes = renderNotes(t, "controller.store=postgres", "controller.databaseSecret.name=sparkwing-db", "controller.storage.type=emptyDir", "controller.dataStore.s3URL=s3://bucket/controller")
	if !strings.Contains(notes, "refuses to store secrets until it has a key") || strings.Contains(notes, "/data/secrets.key") {
		t.Errorf("PostgreSQL notes:\n%s", notes)
	}
	if notes := renderNotes(t, "controller.secretsKey.name=sparkwing-secrets-key"); strings.Contains(notes, "secretsKey.name is empty") {
		t.Errorf("notes with a key still warn about a missing one:\n%s", notes)
	}
	notes = renderNotes(t, "controller.credentialsSecret.name=sparkwing-credentials")
	if !strings.Contains(notes, "that is the live key") || !strings.Contains(notes, "secretsPreviousKey") {
		t.Errorf("notes with a credentials bundle lack the live-key warning:\n%s", notes)
	}
	if strings.Contains(notes, "openssl rand") || strings.Contains(notes, "secretsKey.name is empty") {
		t.Errorf("notes with a credentials bundle claim a key state the chart cannot see:\n%s", notes)
	}
	if !strings.Contains(notes, "/data/secrets.key") || !strings.Contains(notes, "(umask 077 && kubectl") || strings.Contains(notes, "PostgreSQL") {
		t.Errorf("SQLite notes with a credentials bundle:\n%s", notes)
	}
	notes = renderNotes(t, "controller.credentialsSecret.name=sparkwing-credentials", "controller.store=postgres")
	if strings.Contains(notes, "/data/secrets.key") || !strings.Contains(notes, "refuses to store secrets until") {
		t.Errorf("PostgreSQL notes with a credentials bundle:\n%s", notes)
	}
}

func TestNotesDescribeTheRunnerPoolOnlyWhenOneIsRendered(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.4s of real work; the fast class runs under -short")
	}
	for _, tc := range []struct {
		chart, prefix string
		pool          []string
		launcher      string
	}{
		{"sparkwing-full", "sparkwing-runner-bundle.", []string{"Runner pool:"}, "Cloud launcher:"},
		{"sparkwing-runner-bundle", "", []string{"  Runner  ", "Inspect runner logs:", "Verify the runner registered"}, "Claim launcher ->"},
	} {
		t.Run(tc.chart, func(t *testing.T) {
			settings := []string{tc.prefix + "controller.url=https://controller.example"}
			notes := renderChartNotes(t, tc.chart, settings...)
			for _, line := range tc.pool {
				if !strings.Contains(notes, line) {
					t.Errorf("notes for a runner pool lack %q:\n%s", line, notes)
				}
			}
			settings = append(settings, launcherImages(tc.prefix)...)
			settings = append(settings, tc.prefix+"launcher.enabled=true", tc.prefix+"launcher.tokenSecret.name=launcher-token",
				tc.prefix+"launcher.image.repository=registry.example/runner", tc.prefix+"launcher.image.tag=test",
				tc.prefix+"launcher.cpuCeiling=4", tc.prefix+"launcher.memoryCeiling=8Gi")
			notes = renderChartNotes(t, tc.chart, settings...)
			if !strings.Contains(notes, tc.launcher) {
				t.Errorf("notes for a launcher lack %q:\n%s", tc.launcher, notes)
			}
			for _, line := range tc.pool {
				if strings.Contains(notes, line) {
					t.Errorf("notes for a launcher print %q, which describes a pool the chart does not render:\n%s", line, notes)
				}
			}
		})
	}
}

func TestControllerDashboardURLFlag(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.6s of real work; the fast class runs under -short")
	}
	if arg, ok := hasFlag(renderController(t).Args, "--dashboard-url="); ok {
		t.Errorf("default controller unexpectedly passes %s", arg)
	}
	args := renderController(t, "controller.dashboardURL=https://sparkwing.example.com/team").Args
	if !containsArg(args, "--dashboard-url=https://sparkwing.example.com/team") {
		t.Errorf("controller args = %v, want --dashboard-url", args)
	}
}

func TestControllerDatabaseURLIsACredentialFile(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	rendered := renderControllerYAML(t,
		"controller.store=postgres",
		"controller.databaseSecret.name=sparkwing-database",
		"controller.databaseSecret.key=connection",
	)
	ref := credentialRef(t, rendered, "pg-url")
	if ref == nil || ref.Name != "sparkwing-database" || ref.Key != "connection" {
		t.Fatalf("pg-url credential = %+v, want sparkwing-database/connection", ref)
	}
	for _, env := range runnerContainer(t, rendered).Env {
		if env.Name == "SPARKWING_PG_URL" {
			t.Fatal("the database URL still reaches the controller as an environment variable")
		}
	}
}

func TestRunnerUsesDirectSourceAndNoImplicitPackageProxy(t *testing.T) {
	rendered := renderRunner(t)
	env := runnerEnv(t, rendered)
	for _, key := range []string{"GOPROXY", "npm_config_registry", "PIP_INDEX_URL", "PIP_TRUSTED_HOST", "SPARKWING_GITCACHE_URL", "GITHUB_TOKEN", "POD_NAME"} {
		if _, exists := env[key]; exists {
			t.Errorf("runner configures removed environment %s", key)
		}
	}
	container := runnerContainer(t, rendered)
	if len(container.Command) != 1 || container.Command[0] != "/usr/local/bin/sparkwing-runner" {
		t.Fatalf("runner command = %v", container.Command)
	}
	if len(container.Args) == 0 || container.Args[0] != "warm" {
		t.Fatalf("runner args = %v", container.Args)
	}
	for _, arg := range container.Args {
		if strings.HasPrefix(arg, "--gitcache") || strings.HasPrefix(arg, "--dependency-proxy") {
			t.Errorf("removed runner argument %q", arg)
		}
	}
}

func TestRunnerExtraEnvConfiguresPackageManager(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	env := runnerEnv(t, renderRunner(t,
		"runner.extraEnv[0].name=GOPROXY",
		"runner.extraEnv[0].value=https://goproxy.internal"))
	if got := env["GOPROXY"]; got != "https://goproxy.internal" {
		t.Errorf("GOPROXY = %q, want the extraEnv override", got)
	}
}

func TestRunnerCanOptOutOfTriggerClaimsWithoutPackageProxy(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	rendered := renderRunner(t, "runner.alsoClaimTriggers=false")
	if !containsArg(runnerContainer(t, rendered).Args, "--also-claim-triggers=false") {
		t.Error("explicit trigger-claim opt-out was lost")
	}
	env := runnerEnv(t, rendered)
	for _, key := range []string{"GOPROXY", "npm_config_registry", "PIP_INDEX_URL", "PIP_TRUSTED_HOST"} {
		if _, ok := env[key]; ok {
			t.Errorf("%s set without an explicit package mirror", key)
		}
	}
	for _, arg := range runnerContainer(t, rendered).Args {
		if strings.HasPrefix(arg, "--dependency-proxy") {
			t.Errorf("runner args carry %q with no cache deployed", arg)
		}
	}
}

// A runner with no gitcache claims triggers and fetches each run's source
// directly with the credential the controller releases, so the chart renders
// trigger claiming without one.
func TestTriggerClaimingRendersWithoutAGitcache(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	rendered := renderRunner(t)
	args := runnerContainer(t, rendered).Args
	if !containsArg(args, "--also-claim-triggers") {
		t.Errorf("runner args = %v, want trigger claiming", args)
	}
	for _, arg := range args {
		if strings.HasPrefix(arg, "--gitcache") || strings.HasPrefix(arg, "--allow-repo") {
			t.Errorf("runner args carry %q; a direct runner fetches only with what the controller releases", arg)
		}
	}
}

func TestFullChartRunnerHasNoImplicitPackageProxy(t *testing.T) {
	env := runnerEnv(t, helmRender(t, "./sparkwing-full", "charts/sparkwing-runner-bundle/templates/runner-deployment.yaml", "sparkwing"))
	for _, key := range []string{"GOPROXY", "npm_config_registry", "PIP_INDEX_URL", "PIP_TRUSTED_HOST", "SPARKWING_GITCACHE_URL", "POD_NAME"} {
		if _, exists := env[key]; exists {
			t.Errorf("vendored runner configures removed environment %s", key)
		}
	}
}

func TestFullChartPointsTheRunnerAtItsController(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.4s of real work; the fast class runs under -short")
	}
	rendered := helmRenderInNamespace(t, "./sparkwing-full",
		"charts/sparkwing-runner-bundle/templates/runner-deployment.yaml", "sparkwing", "sparkwing")
	const controllerURL = "http://sparkwing-sparkwing-full-controller.sparkwing.svc.cluster.local"
	if args := runnerContainer(t, rendered).Args; !containsArg(args, "--controller="+controllerURL) {
		t.Errorf("runner args = %v, want controller URL %q", args, controllerURL)
	}
}

func argValue(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func TestFullChartControllerURLOverrideWins(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	rendered := helmRender(t, "./sparkwing-full",
		"charts/sparkwing-runner-bundle/templates/runner-deployment.yaml", "sparkwing",
		"nameOverride=wing",
		"sparkwing-runner-bundle.controller.url=https://controller.example.com")
	const want = "--controller=https://controller.example.com"
	if args := runnerContainer(t, rendered).Args; !containsArg(args, want) {
		t.Errorf("runner args = %v, want %q", args, want)
	}
}

func TestFullChartNamingOverrideRequiresControllerURL(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	out := helmRenderError(t, "./sparkwing-full", "sparkwing", "fullnameOverride=wing")
	if !strings.Contains(out, "set sparkwing-runner-bundle.controller.url explicitly") {
		t.Fatalf("render error does not identify the required controller URL override:\n%s", out)
	}
}

func TestFullChartNamingOverrideNeedsNoURLWithoutRunnerBundle(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	helmRenderAll(t, "./sparkwing-full", "sparkwing", "sparkwing",
		"nameOverride=wing", "sparkwing-runner-bundle.enabled=false")
}

func TestConfiguredSecretRefsAreRequired(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.6s of real work; the fast class runs under -short")
	}
	runner := renderRunner(t, "controller.tokenSecret.name=sparkwing-token")
	if strings.Contains(runner, "optional: true") {
		t.Fatalf("configured runner token Secret is optional:\n%s", runner)
	}
}

func TestConfiguredSecretNamesRequireKeys(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 1.5s of real work; the fast class runs under -short")
	}
	tests := []struct {
		name  string
		chart string
		sets  []string
		want  string
	}{
		{
			name:  "runner controller token",
			chart: "./sparkwing-runner-bundle",
			sets:  []string{"controller.tokenSecret.name=sparkwing-token", "controller.tokenSecret.key="},
			want:  "controller.tokenSecret.key is required",
		},
		{
			name:  "full chart runner controller token",
			chart: "./sparkwing-full",
			sets: []string{
				"sparkwing-runner-bundle.controller.tokenSecret.name=sparkwing-token",
				"sparkwing-runner-bundle.controller.tokenSecret.key=",
			},
			want: "controller.tokenSecret.key is required",
		},
		{
			name:  "controller encryption",
			chart: "./sparkwing-full",
			sets:  []string{"controller.secretsKey.name=encryption", "controller.secretsKey.key="},
			want:  "controller.secretsKey.key is required",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			out := helmRenderError(t, test.chart, "sparkwing", test.sets...)
			if !strings.Contains(out, test.want) {
				t.Fatalf("render error does not identify the incomplete Secret reference:\n%s", out)
			}
		})
	}
}

func TestRemovedGitHubWebhookValuesFailTheRender(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.9s of real work; the fast class runs under -short")
	}
	for _, value := range []string{"githubWebhookSecret", "githubStatusToken"} {
		t.Run(value, func(t *testing.T) {
			out := helmRenderError(t, "./sparkwing-full", "sparkwing", "controller."+value+".name=leftover")
			for _, want := range []string{"controller." + value + " was removed", "Per-pipeline GitHub webhooks are removed"} {
				if !strings.Contains(out, want) {
					t.Fatalf("render error lacks %q:\n%s", want, out)
				}
			}
		})
	}
	// safety: --reuse-values carries the old defaults, whose names were empty, so they must still render.
	helmTemplate(t, "sparkwing", "controller.githubWebhookSecret.name=", "controller.githubStatusToken.name=")
}

func TestMaximumLengthReleaseKeepsComponentNamesAndServiceURLsDistinct(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	const namespace = "sparkwing-system"
	const maxHelmReleaseNameLength = 53
	release := strings.Repeat("r", maxHelmReleaseNameLength)
	rendered := helmRenderAll(t, "./sparkwing-full", release, namespace)
	resources := renderedResources(t, rendered)
	assertValidUniqueResourceNames(t, resources)

	controllerService := componentResource(t, resources, "Service", "controller").Metadata.Name

	serviceURL := func(name string) string {
		return "http://" + name + "." + namespace + ".svc.cluster.local"
	}
	controllerURL := serviceURL(controllerService)
	runnerArgs := resourceContainer(t, componentResource(t, resources, "Deployment", "runner")).Args
	for _, want := range []string{"--controller=" + controllerURL} {
		if !containsArg(runnerArgs, want) {
			t.Errorf("runner args = %v, want %q", runnerArgs, want)
		}
	}
}

func TestMaximumLengthOverridesKeepComponentNamesDistinct(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 1.2s of real work; the fast class runs under -short")
	}
	override := strings.Repeat("o", 63)
	for _, test := range []struct {
		name  string
		chart string
		sets  []string
	}{
		{
			name:  "full nameOverride",
			chart: "./sparkwing-full",
			sets:  []string{"nameOverride=" + override, "sparkwing-runner-bundle.controller.url=https://controller.example.com"},
		},
		{
			name:  "full fullnameOverride",
			chart: "./sparkwing-full",
			sets:  []string{"fullnameOverride=" + override, "sparkwing-runner-bundle.controller.url=https://controller.example.com"},
		},
		{
			name:  "runner bundle nameOverride",
			chart: "./sparkwing-runner-bundle",
			sets:  []string{"nameOverride=" + override, "controller.url=https://controller.example.com"},
		},
		{
			name:  "runner bundle fullnameOverride",
			chart: "./sparkwing-runner-bundle",
			sets:  []string{"fullnameOverride=" + override, "controller.url=https://controller.example.com"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			resources := renderedResources(t, helmRenderAll(t, test.chart, "sparkwing", "sparkwing", test.sets...))
			assertValidUniqueResourceNames(t, resources)
			deployments := map[string]string{}
			for _, resource := range resources {
				if resource.Kind == "Deployment" {
					component := resource.Metadata.Labels["app.kubernetes.io/component"]
					deployments[component] = resource.Metadata.Name
				}
			}
			want := 1
			if strings.Contains(test.chart, "sparkwing-full") {
				want = 2
			}
			if len(deployments) != want {
				t.Fatalf("component Deployments = %v, want %d", deployments, want)
			}
		})
	}
}

func containsArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

func TestNeitherChartRendersALogsService(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.6s of real work; the fast class runs under -short")
	}
	for _, chart := range []string{"./sparkwing-full", "./sparkwing-runner-bundle"} {
		t.Run(strings.TrimPrefix(chart, "./"), func(t *testing.T) {
			for _, resource := range renderedResources(t, helmRenderAll(t, chart, "sparkwing", "default")) {
				if resource.Metadata.Labels["app.kubernetes.io/component"] == "logs" {
					t.Errorf("rendered %s %s for the removed logs service", resource.Kind, resource.Metadata.Name)
				}
				for _, c := range resource.Spec.Template.Spec.Containers {
					if got, ok := hasFlag(c.Args, "--logs"); ok {
						t.Errorf("%s %s container %s passes %q; node logs go through the controller",
							resource.Kind, resource.Metadata.Name, c.Name, got)
					}
				}
			}
		})
	}
}

func TestRemovedLogsValuesFailTheRender(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.9s of real work; the fast class runs under -short")
	}
	for _, test := range []struct {
		chart, set, value string
	}{
		{chart: "./sparkwing-runner-bundle", set: "logs.enabled=true", value: "logs was removed"},
		{chart: "./sparkwing-full", set: "sparkwing-runner-bundle.logs.allowUnauthenticated=true", value: "logs was removed"},
		{chart: "./sparkwing-full", set: "controller.logs.url=https://logs.example.com", value: "controller.logs was removed"},
	} {
		t.Run(test.set, func(t *testing.T) {
			out := helmRenderError(t, test.chart, "sparkwing", test.set)
			for _, want := range []string{test.value, "The logs service is removed"} {
				if !strings.Contains(out, want) {
					t.Fatalf("render error lacks %q:\n%s", want, out)
				}
			}
		})
	}
}

func TestRunnerBundleCreatesNoKubernetesPermissions(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	resources := renderedResources(t, helmRenderAll(t, "./sparkwing-runner-bundle", "sparkwing", "default",
		"controller.url=http://controller"))
	for _, resource := range resources {
		switch resource.Kind {
		case "Role", "ClusterRole", "RoleBinding", "ClusterRoleBinding":
			t.Errorf("runner created unused Kubernetes permissions: %s/%s", resource.Kind, resource.Metadata.Name)
		}
	}
}

func TestRunnerBundleMountsNoServiceAccountTokens(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	resources := renderedResources(t, helmRenderAll(t, "./sparkwing-runner-bundle", "sparkwing", "default",
		"controller.url=http://controller"))
	accounts := map[string]string{}
	for _, component := range []string{"runner"} {
		deployment := componentResource(t, resources, "Deployment", component)
		pod := deployment.Spec.Template.Spec
		if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
			t.Errorf("%s pod automounts a ServiceAccount token", component)
		}
		if pod.ServiceAccountName == "" {
			t.Errorf("%s pod names no ServiceAccount", component)
		}
		if owner, dup := accounts[pod.ServiceAccountName]; dup {
			t.Errorf("%s shares ServiceAccount %q with %s", component, pod.ServiceAccountName, owner)
		}
		accounts[pod.ServiceAccountName] = component
	}
	created := map[string]bool{}
	for _, resource := range resources {
		if resource.Kind == "ServiceAccount" {
			created[resource.Metadata.Name] = true
			if resource.AutomountServiceAccountToken == nil || *resource.AutomountServiceAccountToken {
				t.Errorf("ServiceAccount %s defaults to mounting a token", resource.Metadata.Name)
			}
		}
	}
	for name, component := range accounts {
		if !created[name] {
			t.Errorf("%s names ServiceAccount %q that the chart never creates", component, name)
		}
	}
}

func TestFullChartGrantsTheControllerNoKubernetesAccess(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	resources := renderedResources(t, helmRenderAll(t, "./sparkwing-full", "sparkwing", "default"))
	controller := componentResource(t, resources, "Deployment", "controller")
	account := componentResource(t, resources, "ServiceAccount", "controller")
	if account.AutomountServiceAccountToken == nil || *account.AutomountServiceAccountToken {
		t.Error("controller ServiceAccount defaults to mounting a token")
	}
	if pod := controller.Spec.Template.Spec; pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Error("controller pod automounts a ServiceAccount token")
	}
	for _, resource := range resources {
		if (resource.Kind == "Role" || resource.Kind == "ClusterRole" || resource.Kind == "RoleBinding" || resource.Kind == "ClusterRoleBinding") &&
			resource.Metadata.Labels["app.kubernetes.io/component"] == "controller" {
			t.Errorf("%s %s binds the controller to the Kubernetes API, which it never calls", resource.Kind, resource.Metadata.Name)
		}
	}
}

func TestFullChartServiceAccountsDoNotCollideAcrossReleases(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.6s of real work; the fast class runs under -short")
	}
	names := map[string]bool{}
	for _, release := range []string{"sparkwing", "other"} {
		for _, resource := range renderedResources(t, helmRenderAll(t, "./sparkwing-full", release, "default")) {
			if resource.Kind != "ServiceAccount" {
				continue
			}
			if names[resource.Metadata.Name] {
				t.Errorf("ServiceAccount %q renders for both releases; a second install into one namespace fails", resource.Metadata.Name)
			}
			names[resource.Metadata.Name] = true
		}
	}
}

func TestRunnerBundleCanRemountTheRunnerToken(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	resources := renderedResources(t, helmRenderAll(t, "./sparkwing-runner-bundle", "sparkwing", "default",
		"controller.url=http://controller", "runner.automountServiceAccountToken=true"))
	pod := componentResource(t, resources, "Deployment", "runner").Spec.Template.Spec
	if pod.AutomountServiceAccountToken == nil || !*pod.AutomountServiceAccountToken {
		t.Fatalf("runner automountServiceAccountToken = %v, want true; the k8s trigger runner cannot load its in-cluster config without a token",
			pod.AutomountServiceAccountToken)
	}
}

func TestFullChartVendorsTheTightenedRunnerRBAC(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	resources := renderedResources(t, helmRenderAll(t, "./sparkwing-full", "sparkwing", "default"))
	runner := componentResource(t, resources, "Deployment", "runner")
	if pod := runner.Spec.Template.Spec; pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Error("vendored runner pod automounts a ServiceAccount token")
	}
	foundAccount := false
	for _, resource := range resources {
		if resource.Kind == "ServiceAccount" && resource.Metadata.Name == runner.Spec.Template.Spec.ServiceAccountName {
			foundAccount = true
			if resource.AutomountServiceAccountToken == nil || *resource.AutomountServiceAccountToken {
				t.Error("vendored runner ServiceAccount defaults to mounting a token")
			}
		}
		if resource.Kind != "Role" {
			continue
		}
		for _, rule := range resource.Rules {
			for _, res := range rule.Resources {
				if res == "secrets" {
					t.Errorf("Role %s still grants %v on secrets", resource.Metadata.Name, rule.Verbs)
				}
			}
		}
	}
	if !foundAccount {
		t.Error("vendored runner names a ServiceAccount that the chart never creates")
	}
}

func TestRunnerCarriesNoCacheToken(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.6s of real work; the fast class runs under -short")
	}
	for name, rendered := range map[string]string{
		"runner bundle": renderRunner(t, "controller.tokenSecret.name=sparkwing-token", "controller.tokenSecret.key=bearer"),
		"full chart": helmRenderInNamespace(t, "./sparkwing-full",
			"charts/sparkwing-runner-bundle/templates/runner-deployment.yaml", "sparkwing", "sparkwing",
			"sparkwing-runner-bundle.controller.tokenSecret.name=sparkwing-token"),
	} {
		if strings.Contains(rendered, "SPARKWING_CACHE_TOKEN") {
			t.Errorf("%s: the runner Deployment carries SPARKWING_CACHE_TOKEN:\n%s", name, rendered)
		}
	}
}

func TestControllerCarriesNoCacheToken(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	if ref := credentialRef(t, renderControllerYAML(t), "cache-token"); ref != nil {
		t.Fatalf("controller still projects a cache-token credential: %+v", ref)
	}
}

func TestControllerHasNoCacheURLWhenNoCacheIsDeployed(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	controller := renderController(t, "sparkwing-runner-bundle.enabled=false")
	if arg, ok := hasFlag(controller.Args, "--cache-url="); ok {
		t.Errorf("rendered %s with no cache deployed", arg)
	}
}

func hasEmptyDirVolume(volumes []renderedVolume, name string) bool {
	for _, volume := range volumes {
		if volume.Name == name && volume.EmptyDir != nil {
			return true
		}
	}
	return false
}

func hasMount(mounts []renderedVolumeMount, name, path string) bool {
	for _, mount := range mounts {
		if mount.Name == name && mount.MountPath == path {
			return true
		}
	}
	return false
}

func TestChartsDefaultToARestrictedRuntime(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 1.4s of real work; the fast class runs under -short")
	}
	for _, test := range []struct {
		name     string
		chart    string
		template string
	}{
		{name: "controller", chart: "./sparkwing-full", template: "templates/controller-deployment.yaml"},
		{name: "runner", chart: "./sparkwing-runner-bundle", template: "templates/runner-deployment.yaml"},
	} {
		t.Run(test.name, func(t *testing.T) {
			rendered := helmRender(t, test.chart, test.template, "sparkwing")
			doc := deploymentDocument(t, rendered)
			pod := doc.Spec.Template.Spec
			if pod.SecurityContext.SeccompProfile == nil || pod.SecurityContext.SeccompProfile.Type != "RuntimeDefault" {
				t.Fatalf("pod seccomp profile = %+v, want RuntimeDefault", pod.SecurityContext.SeccompProfile)
			}
			container := runnerContainer(t, rendered)
			if container.SecurityContext.ReadOnlyRootFilesystem == nil || !*container.SecurityContext.ReadOnlyRootFilesystem {
				t.Fatalf("readOnlyRootFilesystem = %+v, want true", container.SecurityContext.ReadOnlyRootFilesystem)
			}
			if !hasMount(container.VolumeMounts, "scratch", "/tmp") {
				t.Fatalf("volume mounts = %+v, want a scratch mount at /tmp", container.VolumeMounts)
			}
			if !hasEmptyDirVolume(pod.Volumes, "scratch") {
				t.Fatalf("volumes = %+v, want a scratch emptyDir", pod.Volumes)
			}
		})
	}
}

// safety: an Ingress exposes credentials beyond the cluster, so it requires TLS.
var publishedSets = []string{
	"ingress.enabled=true",
	"ingress.tls[0].secretName=sparkwing-tls",
	"controller.bootstrapAdminToken.name=sparkwing-bootstrap",
}

func TestPublishedControllerWithoutTLSFailsAtRender(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	out := helmRenderError(t, "./sparkwing-full", "sparkwing",
		"ingress.enabled=true", "controller.bootstrapAdminToken.name=sparkwing-bootstrap")
	if !strings.Contains(out, "ingress.tls") || !strings.Contains(out, "kubectl port-forward") {
		t.Fatalf("render error does not name the TLS setting or loopback route:\n%s", out)
	}
}

func TestPublishedControllerRendersWithTLSAndABootstrapToken(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.6s of real work; the fast class runs under -short")
	}
	for name, sets := range map[string][]string{
		"secret name":    publishedSets,
		"no secret name": {"ingress.enabled=true", "ingress.tls[0].hosts[0]=sparkwing.example.com", "controller.bootstrapAdminToken.name=sparkwing-bootstrap"},
		// safety: a seed removed after handoff must not keep a published controller from rendering.
		"no bootstrap token": {"ingress.enabled=true", "ingress.tls[0].secretName=sparkwing-tls"},
	} {
		t.Run(name, func(t *testing.T) {
			rendered := helmRender(t, "./sparkwing-full", "templates/ingress.yaml", "sparkwing", sets...)
			if !strings.Contains(rendered, "kind: Ingress") {
				t.Fatalf("no Ingress rendered:\n%s", rendered)
			}
		})
	}
}

func TestIngressRoutesEveryHostToTheControllerService(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	sets := append(slices.Clone(publishedSets),
		"ingress.hosts[0].host=app.example.com", "ingress.hosts[0].paths[0].path=/",
		"ingress.hosts[1].host=api.example.com", "ingress.hosts[1].paths[0].path=/")
	resources := renderedResources(t, helmRenderAll(t, "./sparkwing-full", "sparkwing", "default", sets...))
	service := componentResource(t, resources, "Service", "controller")
	var ingress struct {
		Spec struct {
			Rules []struct {
				Host string `yaml:"host"`
				HTTP struct {
					Paths []struct {
						Backend struct {
							Service struct {
								Name string `yaml:"name"`
								Port struct {
									Number int `yaml:"number"`
								} `yaml:"port"`
							} `yaml:"service"`
						} `yaml:"backend"`
					} `yaml:"paths"`
				} `yaml:"http"`
			} `yaml:"rules"`
		} `yaml:"spec"`
	}
	rendered := helmRender(t, "./sparkwing-full", "templates/ingress.yaml", "sparkwing", sets...)
	if err := yaml.Unmarshal([]byte(strings.TrimPrefix(rendered, "---\n")), &ingress); err != nil {
		t.Fatalf("decode Ingress: %v\n%s", err, rendered)
	}
	if len(ingress.Spec.Rules) != 2 {
		t.Fatalf("ingress rules = %d, want one per host", len(ingress.Spec.Rules))
	}
	for _, rule := range ingress.Spec.Rules {
		for _, path := range rule.HTTP.Paths {
			if got := path.Backend.Service; got.Name != service.Metadata.Name || got.Port.Number != 80 {
				t.Errorf("host %s routes to %s:%d, want the controller Service %s:80",
					rule.Host, got.Name, got.Port.Number, service.Metadata.Name)
			}
		}
	}
}

func TestIngressWithoutTLSCannotOptOut(t *testing.T) {
	out := helmRenderError(t, "./sparkwing-full", "sparkwing", "ingress.enabled=true", "ingress.allowInsecure=true")
	for _, want := range []string{"ingress.allowInsecure was removed", "ingress.tls", "cert-manager", "kubectl port-forward"} {
		if !strings.Contains(out, want) {
			t.Fatalf("render error lacks supported route %q:\n%s", want, out)
		}
	}
}

func TestRemovedIngressInsecureValueFailsAtRender(t *testing.T) {
	for _, value := range []string{"true", "false"} {
		t.Run(value, func(t *testing.T) {
			out := helmRenderError(t, "./sparkwing-full", "sparkwing", "ingress.enabled=true", "ingress.tls[0].secretName=sparkwing-tls", "ingress.allowInsecure="+value)
			if !strings.Contains(out, "ingress.allowInsecure was removed") {
				t.Fatalf("removed value was accepted or lacks migration guidance:\n%s", out)
			}
		})
	}
}

func TestControllerBehindATLSIngressAssertsHSTS(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.9s of real work; the fast class runs under -short")
	}
	if args := containerArgs(t, helmTemplate(t, "sparkwing", publishedSets...)); !slices.Contains(args, "--hsts") {
		t.Errorf("controller args %v behind a TLS Ingress lack --hsts", args)
	}
	if args := containerArgs(t, helmTemplate(t, "sparkwing")); slices.Contains(args, "--hsts") {
		t.Errorf("controller args %v carry --hsts with no Ingress", args)
	}
	if args := containerArgs(t, helmTemplate(t, "sparkwing", "ingress.tls[0].hosts[0]=sparkwing.example.com")); slices.Contains(args, "--hsts") {
		t.Errorf("controller args %v carry --hsts with no Ingress", args)
	}
}

func TestRemovedWebValuesFailTheRender(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	out := helmRenderError(t, "./sparkwing-full", "sparkwing", "web.logs.url=http://logs.example")
	for _, want := range []string{"web was removed", "The controller serves the dashboard"} {
		if !strings.Contains(out, want) {
			t.Fatalf("render error lacks %q:\n%s", want, out)
		}
	}
}

type renderedResourceGuard struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	} `yaml:"metadata"`
	Spec struct {
		Hard   map[string]string `yaml:"hard"`
		Limits []struct {
			Type           string            `yaml:"type"`
			Max            map[string]string `yaml:"max"`
			Min            map[string]string `yaml:"min"`
			Default        map[string]string `yaml:"default"`
			DefaultRequest map[string]string `yaml:"defaultRequest"`
		} `yaml:"limits"`
	} `yaml:"spec"`
}

func renderResourceGuard(t *testing.T, showOnly string, sets ...string) renderedResourceGuard {
	t.Helper()
	rendered := helmRender(t, "./sparkwing-runner-bundle", showOnly, "sparkwing", sets...)
	var doc renderedResourceGuard
	decoder := yaml.NewDecoder(strings.NewReader(rendered))
	for {
		var candidate renderedResourceGuard
		if err := decoder.Decode(&candidate); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("decode %s: %v\n%s", showOnly, err, rendered)
		}
		if candidate.Kind != "" {
			doc = candidate
		}
	}
	if doc.Kind == "" {
		t.Fatalf("no resource guard rendered from %s:\n%s", showOnly, rendered)
	}
	return doc
}

func TestNamespaceResourceGuardsAreOffByDefault(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	rendered := helmRenderAll(t, "./sparkwing-runner-bundle", "sparkwing", "default")
	for _, kind := range []string{"LimitRange", "ResourceQuota"} {
		if strings.Contains(rendered, "kind: "+kind) {
			t.Errorf("default install renders a %s; an existing release would start failing admission", kind)
		}
	}
}

func TestLimitRangeBoundsOneContainer(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	doc := renderResourceGuard(t, "templates/limitrange.yaml", "limitRange.enabled=true")
	if doc.Kind != "LimitRange" {
		t.Fatalf("kind = %q, want LimitRange", doc.Kind)
	}
	if doc.Metadata.Name != "sparkwing-sparkwing-runner-bundle-limits" {
		t.Errorf("name = %q, want the release-scoped limits name", doc.Metadata.Name)
	}
	if len(doc.Spec.Limits) != 1 {
		t.Fatalf("limits = %d, want one Container entry", len(doc.Spec.Limits))
	}
	entry := doc.Spec.Limits[0]
	if entry.Type != "Container" {
		t.Errorf("type = %q, want Container", entry.Type)
	}
	want := map[string]string{"cpu": "16", "memory": "64Gi"}
	if !reflect.DeepEqual(entry.Max, want) {
		t.Errorf("max = %v, want %v", entry.Max, want)
	}
	if entry.Default["cpu"] != "2" || entry.DefaultRequest["cpu"] != "100m" {
		t.Errorf("default = %v, defaultRequest = %v, want the chart's container defaults", entry.Default, entry.DefaultRequest)
	}
	wantMin := map[string]string{"cpu": "10m", "memory": "16Mi"}
	if !reflect.DeepEqual(entry.Min, wantMin) {
		t.Errorf("min = %v, want the shipped floor %v", entry.Min, wantMin)
	}
}

func TestLimitRangeTakesAnOperatorCeiling(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	doc := renderResourceGuard(t, "templates/limitrange.yaml",
		"limitRange.enabled=true", "limitRange.max.cpu=4", "limitRange.max.memory=8Gi",
		"limitRange.min.cpu=50m")
	entry := doc.Spec.Limits[0]
	want := map[string]string{"cpu": "4", "memory": "8Gi"}
	if !reflect.DeepEqual(entry.Max, want) {
		t.Errorf("max = %v, want %v", entry.Max, want)
	}
	if entry.Min["cpu"] != "50m" {
		t.Errorf("min = %v, want the configured floor", entry.Min)
	}
}

func TestResourceQuotaBoundsTheNamespaceTotal(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	doc := renderResourceGuard(t, "templates/resourcequota.yaml",
		"resourceQuota.enabled=true", "limitRange.enabled=true")
	if doc.Kind != "ResourceQuota" {
		t.Fatalf("kind = %q, want ResourceQuota", doc.Kind)
	}
	if doc.Metadata.Name != "sparkwing-sparkwing-runner-bundle-quota" {
		t.Errorf("name = %q, want the release-scoped quota name", doc.Metadata.Name)
	}
	want := map[string]string{
		"requests.cpu":    "32",
		"requests.memory": "64Gi",
		"limits.cpu":      "64",
		"limits.memory":   "128Gi",
	}
	if !reflect.DeepEqual(doc.Spec.Hard, want) {
		t.Errorf("hard = %v, want %v", doc.Spec.Hard, want)
	}
}

func TestResourceQuotaTakesOperatorTotals(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	doc := renderResourceGuard(t, "templates/resourcequota.yaml",
		"resourceQuota.enabled=true", "limitRange.enabled=true",
		`resourceQuota.hard.requests\.cpu=8`, `resourceQuota.hard.pods=20`)
	if doc.Spec.Hard["requests.cpu"] != "8" || doc.Spec.Hard["pods"] != "20" {
		t.Errorf("hard = %v, want the configured totals including the object count", doc.Spec.Hard)
	}
}

func TestFullChartCarriesTheNamespaceResourceGuards(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	rendered := helmRenderAll(t, "./sparkwing-full", "sparkwing", "default",
		"sparkwing-runner-bundle.controller.tokenSecret.name=tok",
		"sparkwing-runner-bundle.limitRange.enabled=true",
		"sparkwing-runner-bundle.resourceQuota.enabled=true")
	for _, kind := range []string{"LimitRange", "ResourceQuota"} {
		if !strings.Contains(rendered, "kind: "+kind) {
			t.Errorf("flagship chart rendered no %s; the vendored sub-chart may be stale", kind)
		}
	}
}

func TestResourceQuotaWithoutALimitRangeFailsAtRender(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	out := helmRenderError(t, "./sparkwing-runner-bundle", "sparkwing", "resourceQuota.enabled=true")
	if !strings.Contains(out, "requires limitRange.enabled=true") {
		t.Fatalf("render error = %s, want the missing-LimitRange refusal", out)
	}
}

func TestRunnerCarriesNoJobCeilingByDefault(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.2s of real work; the fast class runs under -short")
	}
	args := runnerContainer(t, renderRunner(t)).Args
	for _, name := range []string{"--cpu-ceiling=", "--memory-ceiling="} {
		if arg, ok := hasFlag(args, name); ok {
			t.Errorf("default install passes %s; the ceiling is opt-in", arg)
		}
	}
}

func TestFullChartCarriesControllerCredentialsAsFiles(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.9s of real work; the fast class runs under -short")
	}
	rendered := renderControllerYAML(t,
		"controller.secretsKey.name=sparkwing-secrets-key",
		"controller.secretsPreviousKey.name=sparkwing-secrets-key-old",
		"controller.bootstrapAdminToken.name=sparkwing-bootstrap-admin",
		"controller.credentialsSecret.name=sparkwing-controller-credentials")
	container := runnerContainer(t, rendered)
	if !slices.Contains(container.Args, "--credentials-dir=/etc/sparkwing/credentials") {
		t.Fatalf("args = %+v, want --credentials-dir=/etc/sparkwing/credentials", container.Args)
	}
	if !hasMount(container.VolumeMounts, "credentials", "/etc/sparkwing/credentials") {
		t.Fatalf("volume mounts = %+v, want the credentials volume", container.VolumeMounts)
	}
	for file, want := range map[string]renderedSecretKeyRef{
		"secrets-key":           {Name: "sparkwing-secrets-key", Key: "key"},
		"secrets-key.previous":  {Name: "sparkwing-secrets-key-old", Key: "key"},
		"bootstrap-admin-token": {Name: "sparkwing-bootstrap-admin", Key: "token"},
	} {
		if got := credentialRef(t, rendered, file); got == nil || got.Name != want.Name || got.Key != want.Key {
			t.Errorf("%s credential = %+v, want %s/%s", file, got, want.Name, want.Key)
		}
	}
	if !strings.Contains(rendered, `name: "sparkwing-controller-credentials"`) {
		t.Errorf("the credentialsSecret is not projected whole:\n%s", rendered)
	}
	for _, e := range container.Env {
		if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil {
			t.Errorf("%s still reaches the container as an environment variable", e.Name)
		}
	}
}

func TestFullChartRequiresAuthWithABootstrapTokenByDefault(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.6s of real work; the fast class runs under -short")
	}
	rendered := renderControllerYAML(t,
		"controller.bootstrapAdminToken.name=sparkwing-bootstrap-admin")
	if args := runnerContainer(t, rendered).Args; !slices.Contains(args, "--require-auth") {
		t.Fatalf("args = %+v, want --require-auth by default", args)
	}
	if ref := credentialRef(t, rendered, "bootstrap-admin-token"); ref == nil {
		t.Fatal("the bootstrap admin token is not a credential file")
	}
}

func TestFullChartRefusesAPreviousSecretsKeyWithoutACurrentOne(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	out := helmRenderError(t, "./sparkwing-full", "sparkwing",
		"controller.secretsPreviousKey.name=sparkwing-secrets-key-old")
	if !strings.Contains(out, "controller.secretsKey.name") {
		t.Fatalf("render error does not name the missing current key:\n%s", out)
	}
}

func TestControllerPlacementFlagsRender(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 1.2s of real work; the fast class runs under -short")
	}
	controllerArgs := func(sets ...string) []string {
		return containerArgs(t, helmRender(t, "./sparkwing-full",
			"templates/controller-deployment.yaml", "sparkwing", sets...))
	}

	for _, flag := range []string{"--default-prefer-labels=", "--placement-hold=", "--placement-liveness="} {
		if got, ok := hasFlag(controllerArgs(), flag); ok {
			t.Fatalf("default args carry %q, want the controller's own default", got)
		}
	}

	configured := controllerArgs(
		"controller.defaultPreferLabels[0]=location=local",
		"controller.defaultPreferLabels[1]=team-a",
		"controller.placementHold=45s",
		"controller.placementLiveness=90s",
	)
	if got, _ := hasFlag(configured, "--default-prefer-labels="); got != "--default-prefer-labels=location=local,team-a" {
		t.Fatalf("default prefer labels flag = %q", got)
	}
	if got, _ := hasFlag(configured, "--placement-hold="); got != "--placement-hold=45s" {
		t.Fatalf("placement hold flag = %q", got)
	}
	if got, _ := hasFlag(configured, "--placement-liveness="); got != "--placement-liveness=90s" {
		t.Fatalf("placement liveness flag = %q", got)
	}
}

func TestControllerBucketCeilingFlagsComeFromValues(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.6s of real work; the fast class runs under -short")
	}
	rendered := helmRender(t, "./sparkwing-full", "templates/controller-deployment.yaml", "sparkwing")
	if args := deploymentDocument(t, rendered).Spec.Template.Spec.Containers[0].Args; containsArg(args, "--max-bucket-bytes") {
		t.Errorf("controller args = %v, want no ceiling flag while the operator sets none", args)
	}

	rendered = helmRender(t, "./sparkwing-full", "templates/controller-deployment.yaml", "sparkwing",
		"controller.bucketCeiling.maxBytes=1099511627776",
		"controller.bucketCeiling.maxObjects=5000000",
		"controller.bucketCeiling.warnBytes=879609302220",
		"controller.bucketCeiling.reconcile=30m",
		"controller.bucketCeiling.store=s3://sparkwing-prod/artifacts",
		"controller.bucketCeiling.measurePages=4000")
	container := deploymentDocument(t, rendered).Spec.Template.Spec.Containers[0]
	for flag, want := range map[string]string{
		"--max-bucket-bytes":     "1099511627776",
		"--max-bucket-objects":   "5000000",
		"--warn-bucket-bytes":    "879609302220",
		"--bucket-reconcile":     "30m",
		"--bucket-store":         "s3://sparkwing-prod/artifacts",
		"--bucket-measure-pages": "4000",
	} {
		if got := equalsArgValue(container.Args, flag); got != want {
			t.Errorf("%s = %q, want %q (args %v)", flag, got, want, container.Args)
		}
	}
	if containsArg(container.Args, "--warn-bucket-objects") {
		t.Errorf("controller args = %v, want no flag for a bound the operator left empty", container.Args)
	}
}

// safety: the ceiling flags render into args, and a copy of that block under
// ports would put strings where the API server wants ContainerPort objects.
func TestControllerPortsStayPortsWithTheCeilingOn(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.3s of real work; the fast class runs under -short")
	}
	rendered := helmRender(t, "./sparkwing-full", "templates/controller-deployment.yaml", "sparkwing",
		"controller.bucketCeiling.maxBytes=1099511627776",
		"controller.bucketCeiling.maxObjects=5000000",
		"controller.bucketCeiling.warnBytes=879609302220",
		"controller.bucketCeiling.warnObjects=4000000",
		"controller.bucketCeiling.reconcile=30m",
		"controller.bucketCeiling.store=s3://sparkwing-prod/artifacts",
		"controller.metricsPort=9090")

	var doc struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Ports []map[string]any `yaml:"ports"`
					} `yaml:"containers"`
				} `yaml:"spec"`
			} `yaml:"template"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal([]byte(rendered), &doc); err != nil {
		t.Fatalf("decode controller Deployment: %v\n%s", err, rendered)
	}
	ports := doc.Spec.Template.Spec.Containers[0].Ports
	if len(ports) != 2 {
		t.Fatalf("controller declares %d ports, want http and metrics:\n%s", len(ports), rendered)
	}
	for _, port := range ports {
		name, ok := port["name"].(string)
		if !ok || name == "" {
			t.Errorf("port entry %v carries no name", port)
		}
		number, ok := port["containerPort"].(int)
		if !ok || number <= 0 {
			t.Errorf("port %q has containerPort %v, want a positive number", name, port["containerPort"])
		}
		if len(port) != 2 {
			t.Errorf("port %q carries unexpected fields %v", name, port)
		}
	}

	container := deploymentDocument(t, rendered).Spec.Template.Spec.Containers[0]
	if len(container.Ports) != 2 {
		t.Fatalf("typed decode found %d ports, want 2", len(container.Ports))
	}
	for _, p := range container.Ports {
		if p.Name == "" || p.ContainerPort <= 0 {
			t.Errorf("port %+v is not a ContainerPort object", p)
		}
	}
}

func equalsArgValue(args []string, flag string) string {
	for _, a := range args {
		if after, ok := strings.CutPrefix(a, flag+"="); ok {
			return after
		}
	}
	return argValue(args, flag)
}

// The runner's own default listens on loopback only, so the chart names the
// port a scrape reaches and turns the listener off when told to.
func TestRunnerMetricsFlagFollowsMetricsPort(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: helm renders twice; the fast class runs under -short")
	}
	render := func(sets ...string) []string {
		return containerArgs(t, helmRender(t, "./sparkwing-runner-bundle",
			"templates/runner-deployment.yaml", "sparkwing", sets...))
	}
	if got, _ := hasFlag(render(), "--metrics-addr="); got != "--metrics-addr=:9090" {
		t.Fatalf("default metrics flag = %q, want --metrics-addr=:9090", got)
	}
	if got, ok := hasFlag(render("runner.metricsPort=0"), "--metrics-addr"); !ok || got != "--metrics-addr=" {
		t.Fatalf("metricsPort=0 metrics flag = %q, want --metrics-addr= to disable the listener", got)
	}
}

func TestCloudLauncherPermissionsStayScoped(t *testing.T) {
	for chart, settings := range map[string][]string{
		"./sparkwing-runner-bundle": append(launcherImages(""), "launcher.serviceAccountName=cloud-launcher"),
		"./sparkwing-full":          append(launcherImages("sparkwing-runner-bundle."), "sparkwing-runner-bundle.launcher.serviceAccountName=cloud-launcher"),
	} {
		t.Run(chart, func(t *testing.T) {
			resources := renderedResources(t, helmRenderAll(t, chart, "sparkwing", "cloud", settings...))
			for _, resource := range resources {
				for _, rule := range resource.Rules {
					if slices.Contains(rule.Resources, "mutatingadmissionpolicies") {
						t.Error("launcher grants unused access to mutating admission policies")
					}
				}
			}
			for _, want := range []struct {
				kind, group, resource string
				verbs                 []string
			}{
				{"ClusterRole", "admissionregistration.k8s.io", "validatingadmissionpolicies", []string{"get"}},
				{"ClusterRole", "admissionregistration.k8s.io", "validatingadmissionpolicybindings", []string{"get"}},
				{"ClusterRole", "karpenter.sh", "nodeclaims", []string{"get", "delete"}},
				{"ClusterRole", "karpenter.sh", "nodepools", []string{"get", "list"}},
				{"Role", "batch", "jobs", []string{"create", "get", "list", "patch", "delete"}},
			} {
				found := false
				for _, resource := range resources {
					if resource.Kind != want.kind {
						continue
					}
					for _, rule := range resource.Rules {
						if slices.Contains(rule.APIGroups, want.group) && slices.Contains(rule.Resources, want.resource) {
							found = true
							if want.group == "admissionregistration.k8s.io" && !reflect.DeepEqual(rule.ResourceNames, []string{"sparkwing-cloud-pods-cloud-cloud-jobs", "sparkwing-cloud-jobs-cloud-cloud-jobs"}) {
								t.Errorf("admission reads cover %v, want only the job namespace policies", rule.ResourceNames)
							}
							if want.kind == "Role" && resource.Metadata.Namespace != "cloud-cloud-jobs" {
								t.Errorf("namespace permission in %q, want cloud-cloud-jobs", resource.Metadata.Namespace)
							}
							if !reflect.DeepEqual(rule.Verbs, want.verbs) {
								t.Errorf("%s grants %v on %s, want only %v", want.kind, rule.Verbs, want.resource, want.verbs)
							}
						}
					}
				}
				if !found {
					t.Errorf("missing %s %v permission on %s/%s", want.kind, want.verbs, want.group, want.resource)
				}
			}
		})
	}
}

// A kubelet that re-applies fsGroup on every mount adds group write to the 0600 credential-epoch file, and the
// controller then refuses to start after its first restart.
func TestControllerPodLeavesVolumeOwnershipAloneOnRemount(t *testing.T) {
	out := helmRender(t, "./sparkwing-full", "templates/controller-deployment.yaml", "sparkwing")
	if !strings.Contains(out, "fsGroupChangePolicy: OnRootMismatch") {
		t.Fatalf("controller pod security context lacks fsGroupChangePolicy: OnRootMismatch:\n%s", out)
	}
	if !strings.Contains(out, "/bin/chown") {
		t.Fatal("controller pod lost the init chown that sets the volume root's ownership")
	}
}

func TestControllerRenderRefusesAMissingExternalURL(t *testing.T) {
	const refusal = "sparkwing-full: controller.externalURL is empty. The controller reads it as --external-url " +
		"and refuses to start without it when controller.dataStore.s3URL is empty or controller.deployment=cloud. " +
		"Set it to the address runners use to reach the controller: an https URL, or an http URL of a " +
		"Kubernetes Service (*.svc or *.svc.cluster.local)"
	helm := testenv.Tool(t, "helm")
	noURL := "controller.externalURL="
	bucket := "controller.dataStore.s3URL=s3://bucket/controller"
	cloud := []string{"controller.deployment=cloud", "controller.store=postgres", "controller.databaseSecret.name=sparkwing-db"}
	for _, test := range []struct {
		name    string
		sets    []string
		refused bool
	}{
		{"filesystem data", []string{noURL}, true},
		{"null value", []string{"controller.externalURL=null"}, true},
		{"cloud with an object store", append([]string{noURL, bucket}, cloud...), true},
		{"value set", nil, false},
		{"cloud with the value set", append([]string{bucket}, cloud...), false},
		{"object store", []string{noURL, bucket}, false},
		{"filesystem data with extraArgs", []string{noURL, "controller.extraArgs={--external-url=https://sparkwing.example.com}"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			out, err := exec.Command(helm, helmArgs("./sparkwing-full", "sparkwing", test.sets)...).CombinedOutput()
			switch {
			case test.refused && (err == nil || !strings.Contains(string(out), refusal)):
				t.Fatalf("render error = %v, want %q\n%s", err, refusal, out)
			case !test.refused && err != nil:
				t.Fatalf("render: %v\n%s", err, out)
			}
		})
	}
}

func TestControllerExplicitZeroOverridesTheLimitsProfile(t *testing.T) {
	guards := map[string]string{
		"controller.shedQueueDepth":            "--shed-queue-depth=",
		"controller.claimsPerRunnerMinute":     "--claims-per-runner-minute=",
		"controller.heartbeatsPerRunnerMinute": "--heartbeats-per-runner-minute=",
		"controller.requestsPerMinuteAlarm":    "--requests-per-minute-alarm=",
	}
	defaults := renderController(t, "controller.limitsProfile=cloud").Args
	for value, flag := range guards {
		if got, ok := hasFlag(defaults, flag); ok {
			t.Errorf("unset %s rendered %q, which would override the profile", value, got)
		}
		for _, set := range []string{"0", "2000000"} {
			if args := renderController(t, "controller.limitsProfile=cloud", value+"="+set).Args; !containsArg(args, flag+set) {
				t.Errorf("%s=%s args = %v, want %q", value, set, args, flag+set)
			}
		}
	}
}
