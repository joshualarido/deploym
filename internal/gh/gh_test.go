package gh

import "testing"

func TestParseAuthStatus(t *testing.T) {
	out := `github.com
  ✓ Logged in to github.com account alice (keyring)
  - Active account: true
  - Git operations protocol: https
  - Token: gho_************************************
  - Token scopes: 'gist', 'read:org', 'repo'

  ✓ Logged in to github.com account bob (keyring)
  - Active account: false
  - Git operations protocol: ssh
  - Token scopes: 'gist', 'repo', 'workflow'
`
	a := parseAuthStatus(out)
	if a.Protocol != "https" || len(a.Scopes) != 3 || a.Scopes[2] != "repo" {
		t.Fatalf("got %+v", a)
	}
	if a.CanPushWorkflows() {
		t.Error("https without the workflow scope can't push workflow files")
	}
	a.Scopes = append(a.Scopes, "workflow")
	if !a.CanPushWorkflows() {
		t.Error("with the workflow scope it can")
	}
	if !(AuthInfo{Protocol: "ssh", Scopes: []string{"repo"}}).CanPushWorkflows() {
		t.Error("ssh pushes don't use the token")
	}
	if !(AuthInfo{Protocol: "https"}).CanPushWorkflows() {
		t.Error("unknown scopes shouldn't be reported as a problem")
	}
}
