package initflow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"scarlet/internal/config"
)

func TestWorkflowRenders(t *testing.T) {
	for _, platform := range []string{"linux/amd64", "linux/arm64"} {
		p := filepath.Join(t.TempDir(), "scarlet.yml")
		app := &config.App{Name: "myapp", Branch: "main", Image: "ghcr.io/acme/myapp", Dockerfile: "Dockerfile",
			Context: ".", Platform: platform, Retention: 20}
		if err := writeWorkflow(p, app); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(p)
		var wf map[string]any
		if err := yaml.Unmarshal(b, &wf); err != nil {
			t.Fatalf("invalid yaml: %v\n%s", err, b)
		}
		s := string(b)
		for _, want := range []string{"- main", "IMAGE: ghcr.io/acme/myapp", "package-name: myapp", "min-versions-to-keep: 20", "platforms: " + platform} {
			if !strings.Contains(s, want) {
				t.Errorf("%s: missing %q", platform, want)
			}
		}
		if hasQEMU := strings.Contains(s, "setup-qemu-action"); hasQEMU != (platform != "linux/amd64") {
			t.Errorf("%s: qemu step present=%v", platform, hasQEMU)
		}
		if os.Getenv("DUMP") != "" && platform == "linux/amd64" {
			os.WriteFile(os.Getenv("DUMP"), b, 0o644)
		}
	}
}
