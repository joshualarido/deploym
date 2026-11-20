package config

import (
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
	if got.Release != a.Release || len(got.Volumes) != 1 || got.Environments[Staging] != a.Environments[Staging] {
		t.Fatalf("round trip lost fields:\n%s", b)
	}
	if u := got.Environments[Staging].URL("1.2.3.4"); u != "https://x.com/api" {
		t.Errorf("URL = %s", u)
	}
}
