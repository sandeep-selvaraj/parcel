// Command parcel is the Parcel CLI.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/version"
)

var cliVersion = version.Version

const usage = `parcel: deploy apps to your own server

Usage:
  parcel login --server <url> --token <token>
  parcel whoami
  parcel deploy [dir] [--project name] [--detach] [--preview key | --branch]
  parcel ls [--project name]                      list deployments
  parcel rollback [deployment-id]                 back to the previous (or given) deployment
  parcel redeploy [--preview key]                 restart the live build with current env and databases
  parcel previews                                 list live previews
  parcel previews rm <key>                        take a preview down
  parcel logs [--project name] [-f] [--tail n]    app output
  parcel logs --deployment <id>                   build log
  parcel env ls [--preview]
  parcel env set KEY=value [KEY2=value ...] [--preview]
  parcel env rm KEY [--preview]
  parcel projects                                 list projects
  parcel projects create <name> [project flags]
  parcel projects update [--project name] [project flags]
      project flags: --port n --build-type auto|dockerfile|image|static --image ref
                     --root-dir dir --build-command cmd --output-dir dir
  parcel domains                                  list custom domains
  parcel domains add <hostname>                   attach a domain (prints DNS records)
  parcel domains verify <hostname>                re-check DNS now
  parcel domains rm <hostname>
  parcel git connect <owner/repo> [--branch main] deploy on push via the GitHub App
  parcel git disconnect
  parcel db help                                  managed Postgres, MySQL and Redis
  parcel metrics [--project p | --db name | --host] [--range 24h]
                                                  resource usage now, or over time
  parcel alerts [help]                            alert history and channels
  parcel system [prune]                           version, updates, disk, tunnel; clean up
  parcel users [help]                             people and roles (owners)
  parcel tokens [create <name> | revoke <id>]     your API tokens
  parcel audit [--limit n]                        who changed what (owners)
  parcel version

Commands that act on a project use --project, else .parcel/project.json in
the current directory (written by the first deploy), else the directory name.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "login":
		err = cmdLogin(args)
	case "whoami":
		err = cmdWhoami(args)
	case "deploy":
		err = cmdDeploy(args)
	case "ls", "deployments":
		err = cmdList(args)
	case "logs":
		err = cmdLogs(args)
	case "env":
		err = cmdEnv(args)
	case "projects":
		err = cmdProjects(args)
	case "rollback":
		err = cmdRollback(args)
	case "previews":
		err = cmdPreviews(args)
	case "domains":
		err = cmdDomains(args)
	case "git":
		err = cmdGit(args)
	case "redeploy":
		err = cmdRedeploy(args)
	case "db", "databases", "services":
		if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
			fmt.Print(dbUsage)
			return
		}
		err = cmdDB(args)
	case "users":
		err = cmdUsers(args)
	case "tokens":
		err = cmdTokens(args)
	case "audit":
		err = cmdAudit(args)
	case "alerts":
		err = cmdAlerts(args)
	case "metrics", "top":
		err = cmdMetrics(args)
	case "system", "server":
		err = cmdSystem(args)
	case "version", "--version":
		fmt.Println("parcel", version.Version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

// parseFlags parses fs allowing flags after positional arguments
// (e.g. `parcel env rm KEY --preview`), returning the positionals.
func parseFlags(fs *flag.FlagSet, args []string) []string {
	var pos []string
	for {
		fs.Parse(args)
		if fs.NArg() == 0 {
			return pos
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func connect() (*client, error) {
	c, err := loadConfig()
	if err != nil {
		return nil, err
	}
	return newClient(c), nil
}

// ---- project resolution ----

type projectLink struct {
	Project string `json:"project"`
}

var nonDNS = regexp.MustCompile(`[^a-z0-9-]+`)

// slugify turns a directory name into a valid project name.
func slugify(s string) string {
	s = nonDNS.ReplaceAllString(strings.ToLower(s), "-")
	s = strings.Trim(s, "-")
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	return s
}

// resolveProject picks the project name: flag, then the link file in dir,
// then the directory's name.
func resolveProject(flagValue, dir string) (name string, linked bool, err error) {
	if flagValue != "" {
		return flagValue, false, nil
	}
	if b, err := os.ReadFile(filepath.Join(dir, ".parcel", "project.json")); err == nil {
		var l projectLink
		if err := json.Unmarshal(b, &l); err == nil && l.Project != "" {
			return l.Project, true, nil
		}
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", false, err
	}
	name = slugify(filepath.Base(abs))
	if name == "" {
		return "", false, errors.New("can't derive a project name from this directory; pass --project")
	}
	return name, false, nil
}

func writeLink(dir, project string) error {
	p := filepath.Join(dir, ".parcel")
	if err := os.MkdirAll(p, 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(projectLink{Project: project}, "", "  ")
	if err := os.WriteFile(filepath.Join(p, "project.json"), append(b, '\n'), 0o644); err != nil {
		return err
	}
	// Keep the link out of git by default, like .vercel/.
	return os.WriteFile(filepath.Join(p, ".gitignore"), []byte("*\n"), 0o644)
}

// ---- commands ----

func cmdLogin(args []string) error {
	fs := flag.NewFlagSet("login", flag.ExitOnError)
	server := fs.String("server", "", "parceld URL, e.g. https://parcel.example.com")
	token := fs.String("token", "", "API token from `parceld token create`")
	parseFlags(fs, args)
	if *server == "" || *token == "" {
		return errors.New("usage: parcel login --server <url> --token <token>")
	}
	if _, err := url.ParseRequestURI(*server); err != nil || !strings.HasPrefix(*server, "http") {
		return fmt.Errorf("--server must be an http(s) URL, got %q", *server)
	}
	cfg := cliConfig{Server: strings.TrimSuffix(*server, "/"), Token: *token}
	var me struct{ Email string }
	if err := newClient(cfg).do("GET", "/api/v1/whoami", nil, &me); err != nil {
		return fmt.Errorf("login failed: %w", err)
	}
	path, err := saveConfig(cfg)
	if err != nil {
		return err
	}
	fmt.Printf("Logged in to %s as %s (saved to %s)\n", cfg.Server, me.Email, path)
	return nil
}

func cmdWhoami([]string) error {
	c, err := connect()
	if err != nil {
		return err
	}
	var me struct{ Email, Role string }
	if err := c.do("GET", "/api/v1/whoami", nil, &me); err != nil {
		return err
	}
	fmt.Printf("%s (%s) on %s\n", me.Email, me.Role, c.server)
	return nil
}

type project struct {
	Name         string `json:"name"`
	BuildType    string `json:"build_type"`
	Image        string `json:"image"`
	Port         int    `json:"port"`
	RootDir      string `json:"root_dir"`
	RepoURL      string `json:"repo_url"`
	ProdBranch   string `json:"prod_branch"`
	BuildCommand string `json:"build_command"`
	OutputDir    string `json:"output_dir"`
}

type deployment struct {
	ID            string `json:"id"`
	Status        string `json:"status"`
	Environment   string `json:"environment"`
	PreviewKey    string `json:"preview_key"`
	SourceKind    string `json:"source_kind"`
	RollbackOf    string `json:"rollback_of"`
	URL           string `json:"url"`
	GitSHA        string `json:"git_sha"`
	BuildStrategy string `json:"build_strategy"`
	Error         string `json:"error"`
	CreatedAt     string `json:"created_at"`
}

func cmdDeploy(args []string) error {
	fs := flag.NewFlagSet("deploy", flag.ExitOnError)
	projectFlag := fs.String("project", "", "project name")
	detach := fs.Bool("detach", false, "don't wait for the build to finish")
	preview := fs.String("preview", "", "deploy a preview with this name instead of production")
	branch := fs.Bool("branch", false, "deploy a preview named after the current git branch")
	pos := parseFlags(fs, args)
	dir := "."
	if len(pos) > 0 {
		dir = pos[0]
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	c, err := connect()
	if err != nil {
		return err
	}
	name, linked, err := resolveProject(*projectFlag, dir)
	if err != nil {
		return err
	}

	var p project
	err = c.do("GET", "/api/v1/projects/"+url.PathEscape(name), nil, &p)
	if isNotFound(err) {
		fmt.Printf("Creating project %s\n", name)
		err = c.do("POST", "/api/v1/projects", map[string]string{"name": name}, &p)
	}
	if err != nil {
		return err
	}
	if !linked {
		if err := writeLink(dir, p.Name); err != nil {
			fmt.Fprintf(os.Stderr, "warning: couldn't write .parcel/project.json: %v\n", err)
		}
	}

	q := url.Values{}
	if sha := gitSHA(dir); sha != "" {
		q.Set("git_sha", sha)
	}
	if *branch && *preview == "" {
		b := gitBranch(dir)
		if b == "" {
			return errors.New("--branch: not on a git branch; use --preview <name>")
		}
		*preview = previewSlug(b)
		q.Set("git_ref", b)
	}
	if *preview != "" {
		q.Set("preview", previewSlug(*preview))
	}
	path := "/api/v1/projects/" + url.PathEscape(p.Name) + "/deployments?" + q.Encode()

	var dep deployment
	if p.BuildType == "image" {
		fmt.Printf("Deploying image %s\n", p.Image)
		if err := c.do("POST", path, nil, &dep); err != nil {
			return err
		}
	} else {
		// Stream the tarball straight into the request body.
		pr, pw := io.Pipe()
		statsCh := make(chan packStats, 1)
		go func() {
			st, err := pack(dir, pw)
			statsCh <- st
			pw.CloseWithError(err)
		}()
		fmt.Printf("Uploading %s to %s\n", absPath(dir), c.server)
		resp, err := c.request(c.stream, "POST", path, "application/gzip", pr)
		if err != nil {
			return err
		}
		err = json.NewDecoder(resp.Body).Decode(&dep)
		resp.Body.Close()
		if err != nil {
			return err
		}
		st := <-statsCh
		fmt.Printf("Uploaded %d files (%s)\n", st.Files, humanBytes(st.Bytes))
	}

	fmt.Printf("Deployment %s queued\n", dep.ID)
	if *detach {
		fmt.Printf("Follow it with: parcel logs --deployment %s\n", dep.ID)
		return nil
	}
	return followBuild(c, dep.ID)
}

// followBuild streams a deployment's build log and returns an error if it failed.
func followBuild(c *client, id string) error {
	resp, err := c.request(c.stream, "GET", "/api/v1/deployments/"+url.PathEscape(id)+"/events", "", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var final *deployment
	err = readSSE(resp.Body, func(ev sseEvent) error {
		switch ev.Event {
		case "log":
			fmt.Println(ev.Data)
		case "status":
			var d deployment
			if err := json.Unmarshal([]byte(ev.Data), &d); err != nil {
				return err
			}
			final = &d
		}
		return nil
	})
	if err != nil {
		return err
	}
	if final == nil {
		return errors.New("lost connection before the deployment finished; check `parcel ls`")
	}
	switch final.Status {
	case "ready":
		fmt.Printf("\n✓ Ready: %s\n", final.URL)
		return nil
	default:
		return fmt.Errorf("deployment %s %s: %s", final.ID, final.Status, final.Error)
	}
}

func cmdList(args []string) error {
	fs := flag.NewFlagSet("ls", flag.ExitOnError)
	projectFlag := fs.String("project", "", "project name")
	parseFlags(fs, args)
	c, err := connect()
	if err != nil {
		return err
	}
	name, _, err := resolveProject(*projectFlag, ".")
	if err != nil {
		return err
	}
	var ds []deployment
	if err := c.do("GET", "/api/v1/projects/"+url.PathEscape(name)+"/deployments", nil, &ds); err != nil {
		return err
	}
	if len(ds) == 0 {
		fmt.Printf("No deployments for %s yet. Run `parcel deploy`.\n", name)
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATUS\tENV\tAGE\tCOMMIT\tURL")
	for _, d := range ds {
		sha := d.GitSHA
		if len(sha) > 7 {
			sha = sha[:7]
		}
		u := d.URL
		if d.Status == "failed" && d.Error != "" {
			u = truncate(d.Error, 60)
		}
		env := d.Environment
		if d.PreviewKey != "" {
			env = "preview:" + d.PreviewKey
		}
		if d.RollbackOf != "" && d.Status != "failed" {
			u = strings.TrimSpace(u + " (rollback to " + d.RollbackOf + ")")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", d.ID, d.Status, env, age(d.CreatedAt), sha, u)
	}
	return tw.Flush()
}

func cmdLogs(args []string) error {
	fs := flag.NewFlagSet("logs", flag.ExitOnError)
	projectFlag := fs.String("project", "", "project name")
	follow := fs.Bool("f", false, "keep streaming new output")
	tail := fs.Int("tail", 100, "number of past lines to show")
	depID := fs.String("deployment", "", "show this deployment's build log instead")
	parseFlags(fs, args)
	c, err := connect()
	if err != nil {
		return err
	}
	if *depID != "" {
		return followBuild(c, *depID)
	}
	name, _, err := resolveProject(*projectFlag, ".")
	if err != nil {
		return err
	}
	q := url.Values{"tail": {fmt.Sprint(*tail)}}
	if *follow {
		q.Set("follow", "1")
	}
	resp, err := c.request(c.stream, "GET", "/api/v1/projects/"+url.PathEscape(name)+"/logs?"+q.Encode(), "", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.Copy(os.Stdout, resp.Body)
	return err
}

func cmdEnv(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: parcel env ls|set|rm [--preview]")
	}
	sub := args[0]
	fs := flag.NewFlagSet("env "+sub, flag.ExitOnError)
	projectFlag := fs.String("project", "", "project name")
	preview := fs.Bool("preview", false, "use preview-scoped variables")
	pos := parseFlags(fs, args[1:])
	c, err := connect()
	if err != nil {
		return err
	}
	name, _, err := resolveProject(*projectFlag, ".")
	if err != nil {
		return err
	}
	scope := "production"
	if *preview {
		scope = "preview"
	}
	base := "/api/v1/projects/" + url.PathEscape(name) + "/env"
	q := "?scope=" + scope

	switch sub {
	case "ls", "list":
		var vars []struct{ Key, Value string }
		if err := c.do("GET", base+q, nil, &vars); err != nil {
			return err
		}
		if len(vars) == 0 {
			fmt.Printf("No %s env vars for %s.\n", scope, name)
		}
		for _, v := range vars {
			fmt.Printf("%s=%s\n", v.Key, v.Value)
		}
	case "set", "add":
		if len(pos) == 0 {
			return errors.New("usage: parcel env set KEY=value [KEY2=value ...]")
		}
		for _, kv := range pos {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				return fmt.Errorf("%q is not KEY=value", kv)
			}
			if err := c.do("PUT", base+"/"+url.PathEscape(k)+q, map[string]string{"value": v}, nil); err != nil {
				return fmt.Errorf("set %s: %w", k, err)
			}
			fmt.Printf("Set %s (%s)\n", k, scope)
		}
		fmt.Println(applyHint(scope))
	case "rm", "remove", "unset":
		if len(pos) == 0 {
			return errors.New("usage: parcel env rm KEY")
		}
		for _, k := range pos {
			if err := c.do("DELETE", base+"/"+url.PathEscape(k)+q, nil, nil); err != nil {
				return fmt.Errorf("remove %s: %w", k, err)
			}
			fmt.Printf("Removed %s (%s)\n", k, scope)
		}
		fmt.Println(applyHint(scope))
	default:
		return fmt.Errorf("unknown env command %q: use ls, set or rm", sub)
	}
	return nil
}

func cmdProjects(args []string) error {
	c, err := connect()
	if err != nil {
		return err
	}
	if len(args) > 0 && (args[0] == "create" || args[0] == "update") {
		fs := flag.NewFlagSet("projects "+args[0], flag.ExitOnError)
		projectFlag := fs.String("project", "", "project name (update)")
		pf := projectFlags(fs)
		pos := parseFlags(fs, args[1:])
		body := pf.body(fs)
		if args[0] == "update" {
			name, _, err := resolveProject(*projectFlag, ".")
			if err != nil {
				return err
			}
			if len(body) == 0 {
				return errors.New("nothing to update; pass at least one project flag")
			}
			var p project
			if err := c.do("PATCH", "/api/v1/projects/"+url.PathEscape(name), body, &p); err != nil {
				return err
			}
			printProject(p)
			return nil
		}
		if len(pos) != 1 {
			return errors.New("usage: parcel projects create <name> [flags]")
		}
		body["name"] = pos[0]
		var p project
		if err := c.do("POST", "/api/v1/projects", body, &p); err != nil {
			return err
		}
		fmt.Print("Created ")
		printProject(p)
		return nil
	}
	var ps []project
	if err := c.do("GET", "/api/v1/projects", nil, &ps); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tBUILD\tPORT\tREPO")
	for _, p := range ps {
		b := p.BuildType
		if p.Image != "" {
			b += " (" + p.Image + ")"
		}
		repo := "-"
		if p.RepoURL != "" {
			repo = p.RepoURL + "@" + p.ProdBranch
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\n", p.Name, b, p.Port, repo)
	}
	return tw.Flush()
}

// ---- small helpers ----

func gitSHA(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func absPath(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func age(ts string) string {
	t, err := time.Parse("2006-01-02T15:04:05.000Z", ts)
	if err != nil {
		return ts
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

// applyHint tells the user how to make env changes take effect.
func applyHint(scope string) string {
	if scope == "preview" {
		return "Apply to a live preview with: parcel redeploy --preview <key> (no rebuild)"
	}
	return "Apply with: parcel redeploy (no rebuild)"
}
