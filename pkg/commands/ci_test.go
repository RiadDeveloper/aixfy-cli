package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// GitHub Actions workflow generation (gap 21): aixfy's own design —
// Fast publishes no workflow YAML, so the shape is verified here
// against aixfy's decisions, not against Fast.

func TestGenerateWorkflowYAMLParsesAndHasBuildSteps(t *testing.T) {
	out := GenerateWorkflowYAML(21)
	var wf map[string]any
	if err := yaml.Unmarshal([]byte(out), &wf); err != nil {
		t.Fatalf("generated workflow does not parse as YAML: %v\n%s", err, out)
	}
	if wf["name"] != "Build extension" {
		t.Fatalf("name = %v, want Build extension", wf["name"])
	}
	jobs, ok := wf["jobs"].(map[string]any)
	if !ok {
		t.Fatalf("jobs is %T, want a map", wf["jobs"])
	}
	build, ok := jobs["build"].(map[string]any)
	if !ok {
		t.Fatalf("jobs.build missing")
	}
	if build["runs-on"] != "ubuntu-latest" {
		t.Fatalf("runs-on = %v, want ubuntu-latest", build["runs-on"])
	}
	steps, ok := build["steps"].([]any)
	if !ok || len(steps) < 5 {
		t.Fatalf("steps = %v, want at least 5", build["steps"])
	}
	var runs []string
	var javaVersion any
	for _, s := range steps {
		step, ok := s.(map[string]any)
		if !ok {
			continue
		}
		if r, ok := step["run"].(string); ok {
			runs = append(runs, r)
		}
		if uses, ok := step["uses"].(string); ok && strings.Contains(uses, "setup-java") {
			if w, ok := step["with"].(map[string]any); ok {
				javaVersion = w["java-version"]
			}
		}
	}
	if javaVersion != 21 {
		t.Fatalf("setup-java java-version = %v, want 21", javaVersion)
	}
	joined := strings.Join(runs, "\n")
	for _, want := range []string{"aixfy sync", "aixfy build"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("no step runs %q; runs are:\n%s", want, joined)
		}
	}
	if !strings.Contains(out, "out/*.aix") {
		t.Fatalf("workflow uploads no out/*.aix artifact")
	}
}

func TestJavaMajorFromVersionOutput(t *testing.T) {
	cases := map[string]int{
		"openjdk version \"21.0.2\" 2024-01-16":  21,
		"openjdk version \"17.0.9\" 2023-10-17":  17,
		"java version \"1.8.0_392\"":             8,
		"openjdk version \"11.0.21\" 2023-10-17": 11,
	}
	for in, want := range cases {
		if got, ok := javaMajorFromVersionOutput(in); !ok || got != want {
			t.Fatalf("javaMajorFromVersionOutput(%q) = %d,%v, want %d,true", in, got, ok, want)
		}
	}
	if _, ok := javaMajorFromVersionOutput("no version here"); ok {
		t.Fatalf("garbage version output parsed as a version")
	}
}

func TestJavaMajorFromPath(t *testing.T) {
	cases := map[string]int{
		"/usr/lib/jvm/java-21-openjdk":       21,
		"/home/u/tools/jdk-17":               17,
		"C:\\Program Files\\Temurin\\jdk-11": 11,
	}
	for in, want := range cases {
		if got, ok := javaMajorFromPath(in); !ok || got != want {
			t.Fatalf("javaMajorFromPath(%q) = %d,%v, want %d,true", in, got, ok, want)
		}
	}
	if _, ok := javaMajorFromPath("/opt/jdk"); ok {
		t.Fatalf("version-less path parsed as a version")
	}
}

func TestCIJavaVersionDefaultAndFromJavaHome(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	if got := ciJavaVersion(fs, config.NewDefaultConfig()); got != DefaultCIJavaVersion {
		t.Fatalf("no java_home: got JDK %d, want default %d", got, DefaultCIJavaVersion)
	}
	cfg := config.NewDefaultConfig()
	cfg.JavaHome = os.Getenv("HOME") + "/workspace/tools/jdk-17"
	if got := ciJavaVersion(fs, cfg); got != 17 {
		t.Fatalf("java_home jdk-17: got JDK %d, want 17", got)
	}
}

func TestRunCIWritesRefusesAndOverwrites(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: CITest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	ci := NewCICommand(fs, services.NewLogger())
	target := filepath.Join(dir, ".github", "workflows", "build.yml")
	if code := ci.RunCI(false, false); code != 0 {
		t.Fatalf("first RunCI returned %d", code)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("workflow not written: %v", err)
	}
	var wf map[string]any
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatalf("written workflow does not parse: %v", err)
	}
	if code := ci.RunCI(false, false); code == 0 {
		t.Fatalf("second RunCI without --force succeeded, want a refusal to overwrite")
	}
	if code := ci.RunCI(true, false); code != 0 {
		t.Fatalf("RunCI with --force returned %d", code)
	}
}

func TestRunCIOutsideProjectFails(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	if code := NewCICommand(fs, services.NewLogger()).RunCI(false, false); code == 0 {
		t.Fatalf("RunCI outside a project succeeded, want a loud failure naming aixfy.yml")
	}
}
