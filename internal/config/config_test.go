package config

import (
	"reflect"
	"strings"
	"testing"
)

func validApp() *App {
	return &App{Name: "api", Repo: "acme/api", Image: "ghcr.io/acme/api", Port: 3000,
		Environments: map[string]Environment{Staging: {Domain: "x.com"}}}
}

func TestParseVolume(t *testing.T) {
	good := map[string]Volume{
		"data:/app/data": {"data", "/app/data"},
		" up:/srv/up ":   {"up", "/srv/up"},
	}
	for in, want := range good {
		if got, err := ParseVolume(in); err != nil || got != want {
			t.Errorf("ParseVolume(%q) = %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"data", "Data:/x", "data:relative", "data:/", "data:/a:ro", "/host:/x", "da ta:/x"} {
		if _, err := ParseVolume(in); err == nil {
			t.Errorf("ParseVolume(%q) should fail", in)
		}
	}
}

func TestValidateNewFields(t *testing.T) {
	cases := []struct {
		name string
		edit func(*App)
		err  string
	}{
		{"ok", func(a *App) {
			a.Volumes = []string{"data:/app/data"}
			a.Release = "npx prisma migrate deploy"
			a.Environments[Staging] = Environment{Domain: "x.com", Path: "/api", StripPath: true}
		}, ""},
		{"bad volume", func(a *App) { a.Volumes = []string{"data"} }, "name:/path"},
		{"duplicate volume", func(a *App) { a.Volumes = []string{"d:/a", "d:/b"} }, "used twice"},
		{"multiline release", func(a *App) { a.Release = "a\nb" }, "single line"},
		{"path without domain", func(a *App) { a.Environments[Staging] = Environment{HostPort: 8080, Path: "/api"} }, "no domain"},
		{"trailing slash", func(a *App) { a.Environments[Staging] = Environment{Domain: "x.com", Path: "/api/"} }, "no trailing slash"},
		{"root path", func(a *App) { a.Environments[Staging] = Environment{Domain: "x.com", Path: "/"} }, "no trailing slash"},
		{"multi paths ok", func(a *App) {
			a.Environments[Staging] = Environment{Domain: "x.com", Paths: []string{"/api", "/.well-known"}}
		}, ""},
		{"multi paths with strip_path ok", func(a *App) {
			a.Environments[Staging] = Environment{Domain: "x.com", Paths: []string{"/api", "/.well-known"}, StripPath: true}
		}, ""},
		{"root in paths ok without strip_path", func(a *App) {
			a.Environments[Staging] = Environment{Domain: "x.com", Paths: []string{"/"}}
		}, ""},
		{"root in paths with strip_path", func(a *App) {
			a.Environments[Staging] = Environment{Domain: "x.com", Paths: []string{"/", "/api"}, StripPath: true}
		}, "strip_path cannot be used with root path"},
		{"both path and paths", func(a *App) {
			a.Environments[Staging] = Environment{Domain: "x.com", Path: "/api", Paths: []string{"/.well-known"}}
		}, "not both"},
		{"paths without domain", func(a *App) {
			a.Environments[Staging] = Environment{HostPort: 8080, Paths: []string{"/api", "/.well-known"}}
		}, "no domain"},
		{"duplicate in paths", func(a *App) {
			a.Environments[Staging] = Environment{Domain: "x.com", Paths: []string{"/api", "/api"}}
		}, "duplicate path"},
		{"trailing slash in paths", func(a *App) {
			a.Environments[Staging] = Environment{Domain: "x.com", Paths: []string{"/api", "/.well-known/"}}
		}, "no trailing slash"},
		{"missing leading slash in paths", func(a *App) {
			a.Environments[Staging] = Environment{Domain: "x.com", Paths: []string{"api"}}
		}, "no trailing slash"},
		{"empty entry in paths", func(a *App) {
			a.Environments[Staging] = Environment{Domain: "x.com", Paths: []string{"/api", ""}}
		}, "no trailing slash"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := validApp()
			c.edit(a)
			err := a.Validate()
			if c.err == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
				t.Fatalf("err = %v, want it to mention %q", err, c.err)
			}
		})
	}
}

func TestMarshalRoundTrip(t *testing.T) {
	a := validApp()
	a.Volumes = []string{"data:/app/data"}
	a.Release = "npx prisma migrate deploy"
	a.Environments[Staging] = Environment{Domain: "x.com", Path: "/api", StripPath: true}
	b, err := a.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseApp(b)
	if err != nil {
		t.Fatal(err)
	}
	if got.Release != a.Release || len(got.Volumes) != 1 || !reflect.DeepEqual(got.Environments[Staging], a.Environments[Staging]) {
		t.Fatalf("round trip lost fields:\n%s", b)
	}
	if u := got.Environments[Staging].URL("1.2.3.4"); u != "https://x.com/api" {
		t.Errorf("URL = %s", u)
	}
}

func TestPathsYAMLAndHelpers(t *testing.T) {
	raw := `
app: api
repo: acme/api
image: ghcr.io/acme/api
port: 3000
environments:
  staging:
    domain: x.com
    paths: [/api, /.well-known]
  production:
    domain: x.com
    paths: [/api]
`
	a, err := ParseApp([]byte(raw))
	if err != nil {
		t.Fatalf("ParseApp failed: %v", err)
	}
	st := a.Environments[Staging]
	wantPaths := []string{"/api", "/.well-known"}
	if !reflect.DeepEqual(st.RoutePaths(), wantPaths) {
		t.Errorf("RoutePaths = %v, want %v", st.RoutePaths(), wantPaths)
	}
	if u := st.URL("1.2.3.4"); u != "https://x.com (/api, /.well-known)" {
		t.Errorf("multi-path URL = %q", u)
	}
	if u := a.Environments[Production].URL("1.2.3.4"); u != "https://x.com/api" {
		t.Errorf("single-item paths URL = %q", u)
	}
	if got := (Environment{Domain: "x.com"}).RoutePaths(); !reflect.DeepEqual(got, []string{"/"}) {
		t.Errorf("whole-domain RoutePaths = %v", got)
	}
	if got := (Environment{HostPort: 8080}).RoutePaths(); got != nil {
		t.Errorf("host_port RoutePaths = %v, want nil", got)
	}

	b, err := a.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseApp(b)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Environments[Staging], st) {
		t.Fatalf("round trip lost paths:\n%s", b)
	}
}
