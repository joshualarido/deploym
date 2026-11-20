// Package gh talks to GitHub through the `gh` CLI, reusing its auth.
package gh

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"os/user"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Workflow is the file name scarlet generates under .github/workflows.
const Workflow = "scarlet.yml"

func run(args ...string) ([]byte, error) {
	if _, err := exec.LookPath("gh"); err != nil {
		return nil, errors.New("the GitHub CLI `gh` is required: https://cli.github.com (then `gh auth login`)")
	}
	var out, errb bytes.Buffer
	cmd := exec.Command("gh", args...)
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("gh %s: %s", args[0], msg)
	}
	return out.Bytes(), nil
}

func api(path string, v any) error {
	b, err := run("api", path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

type Repo struct {
	NameWithOwner    string `json:"nameWithOwner"`
	IsPrivate        bool   `json:"isPrivate"`
	DefaultBranchRef struct {
		Name string `json:"name"`
	} `json:"defaultBranchRef"`
}

func (r Repo) Owner() string { o, _, _ := strings.Cut(r.NameWithOwner, "/"); return o }
func (r Repo) Name() string  { _, n, _ := strings.Cut(r.NameWithOwner, "/"); return n }

// CurrentRepo resolves the GitHub repo of the current directory.
func CurrentRepo() (Repo, error) {
	var r Repo
	b, err := run("repo", "view", "--json", "nameWithOwner,isPrivate,defaultBranchRef")
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(b, &r)
}

// Login returns the authenticated user's login.
func Login() (string, error) {
	var u struct {
		Login string `json:"login"`
	}
	return u.Login, api("user", &u)
}

type Commit struct {
	SHA     string
	Message string // first line
	Author  string
	Date    time.Time
	URL     string
}

func (c Commit) Short() string { return Short(c.SHA) }

func Short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// Commits lists the latest n commits on branch.
func Commits(repo, branch string, n int) ([]Commit, error) {
	var raw []struct {
		SHA     string `json:"sha"`
		HTMLURL string `json:"html_url"`
		Commit  struct {
			Message string `json:"message"`
			Author  struct {
				Name string    `json:"name"`
				Date time.Time `json:"date"`
			} `json:"author"`
		} `json:"commit"`
		Author *struct {
			Login string `json:"login"`
		} `json:"author"`
	}
	path := fmt.Sprintf("repos/%s/commits?sha=%s&per_page=%d", repo, url.QueryEscape(branch), n)
	if err := api(path, &raw); err != nil {
		return nil, err
	}
	cs := make([]Commit, 0, len(raw))
	for _, r := range raw {
		msg, _, _ := strings.Cut(r.Commit.Message, "\n")
		author := r.Commit.Author.Name
		if r.Author != nil && r.Author.Login != "" {
			author = r.Author.Login
		}
		cs = append(cs, Commit{SHA: r.SHA, Message: msg, Author: author, Date: r.Commit.Author.Date, URL: r.HTMLURL})
	}
	return cs, nil
}

// Build is the latest workflow run for a commit.
type Build struct {
	Status     string // queued, in_progress, completed
	Conclusion string // success, failure, cancelled, ...
	URL        string
	CreatedAt  time.Time
}

func (b Build) Succeeded() bool { return b.Status == "completed" && b.Conclusion == "success" }
func (b Build) Running() bool   { return b.Status != "completed" }

// Builds maps commit SHA -> its most recent scarlet build.
// Rebuilds triggered via workflow_dispatch are titled "scarlet build <sha>".
func Builds(repo string) (map[string]Build, error) {
	var raw struct {
		Runs []struct {
			HeadSHA      string    `json:"head_sha"`
			Event        string    `json:"event"`
			Status       string    `json:"status"`
			Conclusion   string    `json:"conclusion"`
			HTMLURL      string    `json:"html_url"`
			DisplayTitle string    `json:"display_title"`
			CreatedAt    time.Time `json:"created_at"`
		} `json:"workflow_runs"`
	}
	path := fmt.Sprintf("repos/%s/actions/workflows/%s/runs?per_page=100", repo, Workflow)
	if err := api(path, &raw); err != nil {
		if strings.Contains(err.Error(), "Not Found") {
			return map[string]Build{}, nil // workflow not pushed yet
		}
		return nil, err
	}
	m := map[string]Build{}
	for _, r := range raw.Runs { // newest first
		sha := r.HeadSHA
		if r.Event == "workflow_dispatch" {
			if s, ok := strings.CutPrefix(r.DisplayTitle, "scarlet build "); ok {
				sha = strings.TrimSpace(s)
			}
		}
		if _, seen := m[sha]; !seen {
			m[sha] = Build{Status: r.Status, Conclusion: r.Conclusion, URL: r.HTMLURL, CreatedAt: r.CreatedAt}
		}
	}
	return m, nil
}

// Rebuild triggers the scarlet workflow for a specific commit.
func Rebuild(repo, branch, sha string) error {
	_, err := run("workflow", "run", Workflow, "-R", repo, "--ref", branch, "-f", "sha="+sha)
	return err
}

// ResolveCommit expands a short SHA, branch or tag to a commit.
func ResolveCommit(repo, ref string) (Commit, error) {
	var r struct {
		SHA     string `json:"sha"`
		HTMLURL string `json:"html_url"`
		Commit  struct {
			Message string `json:"message"`
			Author  struct {
				Name string    `json:"name"`
				Date time.Time `json:"date"`
			} `json:"author"`
		} `json:"commit"`
	}
	if err := api(fmt.Sprintf("repos/%s/commits/%s", repo, url.PathEscape(ref)), &r); err != nil {
		return Commit{}, err
	}
	msg, _, _ := strings.Cut(r.Commit.Message, "\n")
	return Commit{SHA: r.SHA, Message: msg, Author: r.Commit.Author.Name, Date: r.Commit.Author.Date, URL: r.HTMLURL}, nil
}

// LatestBuilt returns the newest commit on branch whose build succeeded.
func LatestBuilt(repo, branch string) (Commit, error) {
	commits, err := Commits(repo, branch, 50)
	if err != nil {
		return Commit{}, err
	}
	builds, err := Builds(repo)
	if err != nil {
		return Commit{}, err
	}
	for _, c := range commits {
		if b, ok := builds[c.SHA]; ok && b.Succeeded() {
			return c, nil
		}
	}
	return Commit{}, fmt.Errorf("no successful scarlet build on %s yet (push a commit, or check the Actions tab)", branch)
}

// Behind returns how many commits branch has that sha doesn't.
func Behind(repo, sha, branch string) (int, error) {
	var r struct {
		AheadBy int `json:"ahead_by"`
	}
	err := api(fmt.Sprintf("repos/%s/compare/%s...%s", repo, sha, url.PathEscape(branch)), &r)
	return r.AheadBy, err
}

var (
	actorOnce sync.Once
	actor     string
)

// Actor is the GitHub login used to attribute deploys (falls back to the OS user).
func Actor() string {
	actorOnce.Do(func() {
		if l, err := Login(); err == nil && l != "" {
			actor = l
			return
		}
		if u, err := user.Current(); err == nil {
			// Windows reports DOMAIN\user; keep just the user.
			actor = u.Username[strings.LastIndex(u.Username, `\`)+1:]
		}
	})
	return actor
}

var remoteRe = regexp.MustCompile(`github\.com[:/]([^/]+/[^/]+?)(\.git)?/?$`)

// LocalRepo returns owner/name of the git repo in the current directory
// from its origin remote, without calling GitHub. Empty if not in a repo.
func LocalRepo() string {
	out, err := exec.Command("git", "remote", "get-url", "origin").Output()
	if err != nil {
		return ""
	}
	if m := remoteRe.FindStringSubmatch(strings.TrimSpace(string(out))); m != nil {
		return m[1]
	}
	return ""
}

// LatestRelease returns the tag of repo's newest published release.
func LatestRelease(repo string) (string, error) {
	var r struct {
		TagName string `json:"tagName"`
	}
	b, err := run("release", "view", "-R", repo, "--json", "tagName")
	if err != nil {
		return "", err
	}
	return r.TagName, json.Unmarshal(b, &r)
}

// DownloadAsset saves the release asset named asset to path (overwriting it).
func DownloadAsset(repo, tag, asset, path string) error {
	_, err := run("release", "download", tag, "-R", repo, "-p", asset, "-O", path, "--clobber")
	return err
}

// AuthInfo is what `gh auth status` says about the github.com login.
type AuthInfo struct {
	Protocol string   // git operations protocol: https or ssh
	Scopes   []string // OAuth token scopes; empty when gh doesn't list them
}

// Auth reads `gh auth status` for github.com.
func Auth() (AuthInfo, error) {
	out, err := exec.Command("gh", "auth", "status", "--hostname", "github.com").CombinedOutput()
	if err != nil {
		return AuthInfo{}, err
	}
	return parseAuthStatus(string(out)), nil
}

func parseAuthStatus(s string) AuthInfo {
	var a AuthInfo
	active := true // only read the active account's lines
	for _, line := range strings.Split(s, "\n") {
		l := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-✓X!"))
		switch {
		case strings.HasPrefix(l, "Logged in to"):
			active = true
		case strings.HasPrefix(l, "Active account:"):
			active = strings.TrimSpace(strings.TrimPrefix(l, "Active account:")) == "true"
		case !active:
		case strings.HasPrefix(l, "Git operations protocol:"):
			a.Protocol = strings.TrimSpace(strings.TrimPrefix(l, "Git operations protocol:"))
		case strings.HasPrefix(l, "Token scopes:"):
			for _, sc := range strings.Split(strings.TrimPrefix(l, "Token scopes:"), ",") {
				if sc = strings.Trim(strings.TrimSpace(sc), "'\""); sc != "" && sc != "none" {
					a.Scopes = append(a.Scopes, sc)
				}
			}
		}
	}
	return a
}

// CanPushWorkflows reports whether pushes over gh's HTTPS credentials may
// change files under .github/workflows (GitHub requires the workflow scope).
// SSH pushes and tokens without listed scopes (fine-grained) are assumed fine.
func (a AuthInfo) CanPushWorkflows() bool {
	if a.Protocol != "https" || len(a.Scopes) == 0 {
		return true
	}
	for _, s := range a.Scopes {
		if s == "workflow" {
			return true
		}
	}
	return false
}
