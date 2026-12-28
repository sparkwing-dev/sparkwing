package jobs

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	yaml "go.yaml.in/yaml/v3"
)

var pinnedImage = regexp.MustCompile(`^(?:[\w.-]+:[0-9]+/)?[\w./-]+(?::[\w.-]+)?@sha256:[0-9a-f]{64}$`)

func requirePinnedImage(t *testing.T, site, image string) {
	t.Helper()
	if !pinnedImage.MatchString(image) {
		t.Errorf("%s: image %q is not pinned; write it as repo:tag@sha256:<64 hex digits>", site, image)
	}
}

func TestPinnedImageShape(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("a", 64)
	for name, test := range map[string]struct {
		image string
		want  bool
	}{
		"tag and digest":           {"postgres:17" + digest, true},
		"digest without a tag":     {"registry.example/postgres" + digest, true},
		"registry port":            {"host:5000/team/img:1.2" + digest, true},
		"tag alone":                {"postgres:17", false},
		"name alone":               {"postgres", false},
		"registry port, tag alone": {"host:5000/img:1.2", false},
		"short digest":             {"postgres:17" + digest[:70], false},
		"long digest":              {"postgres:17" + digest + "a", false},
		"variable tag":             {"postgres:${{ matrix.pg }}" + digest, false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := pinnedImage.MatchString(test.image); got != test.want {
				t.Errorf("pinned(%q) = %t, want %t", test.image, got, test.want)
			}
		})
	}
}

// safety: an expression yields the last operand of one of its || branches, so
// each of those must be a quoted image, or an empty string for a job that starts none.
func workflowImages(value string) []string {
	expression, ok := strings.CutPrefix(value, "${{")
	if !ok {
		return []string{value}
	}
	expression, ok = strings.CutSuffix(expression, "}}")
	if !ok {
		return []string{value}
	}
	var images []string
	for _, branch := range strings.Split(expression, "||") {
		operands := strings.Split(branch, "&&")
		result := strings.TrimSpace(operands[len(operands)-1])
		if result == "''" {
			continue
		}
		if len(result) > 1 && strings.HasPrefix(result, "'") && strings.HasSuffix(result, "'") {
			result = result[1 : len(result)-1]
		}
		images = append(images, result)
	}
	return images
}

func workflowJobImages(t *testing.T, site string, job *yaml.Node) (images []string) {
	t.Helper()
	declared := map[string]*yaml.Node{}
	if container := mappingValue(job, "container"); container != nil {
		declared["container"] = container
	}
	if services := mappingValue(job, "services"); services != nil {
		for i := 0; i+1 < len(services.Content); i += 2 {
			declared["service "+services.Content[i].Value] = services.Content[i+1]
		}
	}
	for name, node := range declared {
		if node.Kind == yaml.MappingNode {
			node = mappingValue(node, "image")
		}
		if node == nil || node.Kind != yaml.ScalarNode {
			t.Errorf("%s: %s names no image", site, name)
			continue
		}
		images = append(images, workflowImages(node.Value)...)
	}
	return images
}

func TestWorkflowJobImagesReadsContainersAndServices(t *testing.T) {
	for name, test := range map[string]struct {
		job  string
		want []string
	}{
		"container string":       {"container: golang:1.27", []string{"golang:1.27"}},
		"container image":        {"container: {image: 'golang:1.27'}", []string{"golang:1.27"}},
		"service image":          {"services: {db: {image: 'postgres:17'}}", []string{"postgres:17"}},
		"conditional image":      {"container: \"${{ matrix.gate == 'x' && 'a:1' || '' }}\"", []string{"a:1"}},
		"either of two images":   {"container: \"${{ matrix.gate == 'x' && 'a:1' || 'b' }}\"", []string{"a:1", "b"}},
		"image from a variable":  {"container: \"${{ matrix.image }}\"", []string{"matrix.image"}},
		"neither names an image": {"steps: []", nil},
	} {
		t.Run(name, func(t *testing.T) {
			var doc yaml.Node
			if err := yaml.Unmarshal([]byte(test.job), &doc); err != nil {
				t.Fatal(err)
			}
			if got := workflowJobImages(t, name, doc.Content[0]); !slices.Equal(got, test.want) {
				t.Errorf("images = %q, want %q", got, test.want)
			}
		})
	}
}

func TestEveryWorkflowPinsContainerAndServiceImagesByDigest(t *testing.T) {
	found := 0
	for _, name := range workflowFileNames(t) {
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(readHostedCIFile(t, ".github/workflows/"+name)), &doc); err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		jobs := mappingValue(&doc, "jobs")
		for i := 0; i+1 < len(jobs.Content); i += 2 {
			site := name + "/" + jobs.Content[i].Value
			for _, image := range workflowJobImages(t, site, jobs.Content[i+1]) {
				found++
				requirePinnedImage(t, site, image)
			}
		}
	}
	if found == 0 {
		t.Fatal("no workflow names an image, so this guard checks nothing")
	}
}

func TestPipelineImagesArePinnedByDigest(t *testing.T) {
	const name = ".sparkwing/jobs/images.go"
	file, err := parser.ParseFile(token.NewFileSet(), name, readHostedCIFile(t, name), 0)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	ast.Inspect(file, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if !ok {
			return true
		}
		image, err := strconv.Unquote(literal.Value)
		if err != nil {
			t.Fatal(err)
		}
		found++
		requirePinnedImage(t, name, image)
		return true
	})
	if found == 0 {
		t.Fatalf("%s names no image, so this guard checks nothing", name)
	}
}

func TestStagingTypeScriptExamplePinsItsImage(t *testing.T) {
	const name = "examples/staging-typescript/.sparkwing/main.ts"
	images := regexp.MustCompile(`\bimage: "([^"]*)"`).FindAllStringSubmatch(readHostedCIFile(t, name), -1)
	if len(images) == 0 {
		t.Fatalf("%s names no image, so this guard checks nothing", name)
	}
	for _, image := range images {
		requirePinnedImage(t, name, image[1])
	}
}

func dockerfileExternalImages(body string) []string {
	stages := map[string]bool{"scratch": true}
	from := regexp.MustCompile(`(?i)^FROM\s+(?:--\S+\s+)*(\S+)(?:\s+AS\s+(\S+))?`)
	source := regexp.MustCompile(`[-,]from=([^\s,]+)`)
	var images []string
	for _, line := range strings.Split(body, "\n") {
		var refs []string
		stage := from.FindStringSubmatch(line)
		if stage != nil {
			refs = append(refs, stage[1])
		} else if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			for _, ref := range source.FindAllStringSubmatch(line, -1) {
				refs = append(refs, ref[1])
			}
		}
		for _, ref := range refs {
			if !stages[ref] {
				images = append(images, ref)
			}
		}
		if stage != nil && stage[2] != "" {
			stages[stage[2]] = true
		}
	}
	return images
}

func TestDockerfileExternalImagesSkipsStages(t *testing.T) {
	body := `FROM --platform=$BUILDPLATFORM golang:1 AS build
# COPY --from=commented /a /b
RUN --mount=type=bind,from=mounted:1,target=/m true
FROM scratch AS empty
from debian
COPY --chown=1:1 --from=node:22 /a /b
COPY --from=build /a /b
FROM build AS release
`
	want := []string{"golang:1", "mounted:1", "debian", "node:22"}
	if got := dockerfileExternalImages(body); !slices.Equal(got, want) {
		t.Errorf("external images = %q, want %q", got, want)
	}
}

func TestBuildDockerfilesPinEveryExternalImageByDigest(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(root, "build", "Dockerfile.*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("build/ holds no Dockerfile, so this guard checks nothing")
	}
	for _, file := range files {
		name := "build/" + filepath.Base(file)
		images := dockerfileExternalImages(readHostedCIFile(t, name))
		if len(images) == 0 {
			t.Errorf("%s names no external image, so this guard checks nothing in it", name)
		}
		for _, image := range images {
			requirePinnedImage(t, name, image)
		}
	}
}
