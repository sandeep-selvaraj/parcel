package main

import (
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"text/tabwriter"
)

// ---- project flags ----

type projectFlagSet struct {
	port                                               *int
	buildType, image, rootDir, buildCommand, outputDir *string
}

func projectFlags(fs *flag.FlagSet) projectFlagSet {
	return projectFlagSet{
		port:         fs.Int("port", 0, "port the app listens on (default 3000)"),
		buildType:    fs.String("build-type", "", "auto, dockerfile, image or static"),
		image:        fs.String("image", "", "image to deploy (build-type image)"),
		rootDir:      fs.String("root-dir", "", "app directory inside the repo"),
		buildCommand: fs.String("build-command", "", "static sites: build command (default: npm run build if present)"),
		outputDir:    fs.String("output-dir", "", "static sites: directory to serve (default: auto-detect)"),
	}
}

// body returns the JSON fields for flags that were set explicitly, so
// `projects update --output-dir ""` can clear a value.
func (pf projectFlagSet) body(fs *flag.FlagSet) map[string]any {
	body := map[string]any{}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "port":
			body["port"] = *pf.port
		case "build-type":
			body["build_type"] = *pf.buildType
		case "image":
			body["image"] = *pf.image
		case "root-dir":
			body["root_dir"] = *pf.rootDir
		case "build-command":
			body["build_command"] = *pf.buildCommand
		case "output-dir":
			body["output_dir"] = *pf.outputDir
		}
	})
	if _, ok := body["image"]; ok {
		if _, set := body["build_type"]; !set {
			body["build_type"] = "image"
		}
	}
	return body
}

func printProject(p project) {
	fmt.Printf("project %s (build: %s, port: %d", p.Name, p.BuildType, p.Port)
	if p.BuildCommand != "" {
		fmt.Printf(", build command: %q", p.BuildCommand)
	}
	if p.OutputDir != "" {
		fmt.Printf(", output: %s", p.OutputDir)
	}
	if p.RepoURL != "" {
		fmt.Printf(", repo: %s@%s", p.RepoURL, p.ProdBranch)
	}
	fmt.Println(")")
}

// ---- previews ----

// previewSlug turns a branch name into a preview key.
func previewSlug(s string) string {
	s = slugify(s)
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	if len(s) > 30 {
		s = strings.Trim(s[:30], "-")
	}
	return s
}

func gitBranch(dir string) string {
	out, err := exec.Command("git", "-C", dir, "symbolic-ref", "--short", "-q", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func cmdPreviews(args []string) error {
	fs := flag.NewFlagSet("previews", flag.ExitOnError)
	projectFlag := fs.String("project", "", "project name")
	pos := parseFlags(fs, args)
	c, err := connect()
	if err != nil {
		return err
	}
	name, _, err := resolveProject(*projectFlag, ".")
	if err != nil {
		return err
	}
	base := "/api/v1/projects/" + url.PathEscape(name) + "/previews"
	if len(pos) > 0 && (pos[0] == "rm" || pos[0] == "remove") {
		if len(pos) != 2 {
			return errors.New("usage: parcel previews rm <key>")
		}
		if err := c.do("DELETE", base+"/"+url.PathEscape(pos[1]), nil, nil); err != nil {
			return err
		}
		fmt.Printf("Preview %s is down.\n", pos[1])
		return nil
	}
	if len(pos) > 0 && pos[0] != "ls" {
		return fmt.Errorf("unknown previews command %q", pos[0])
	}
	var ps []struct {
		Key        string     `json:"key"`
		URL        string     `json:"url"`
		Live       bool       `json:"live"`
		PRNumber   int        `json:"pr_number"`
		Deployment deployment `json:"latest"`
	}
	if err := c.do("GET", base, nil, &ps); err != nil {
		return err
	}
	if len(ps) == 0 {
		fmt.Printf("No previews for %s. Deploy one with `parcel deploy --branch`.\n", name)
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "PREVIEW\tLATEST\tAGE\tURL")
	for _, p := range ps {
		key := p.Key
		if p.PRNumber > 0 {
			key += fmt.Sprintf(" (PR #%d)", p.PRNumber)
		}
		u := p.URL
		if !p.Live {
			u = "(not live yet)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", key, p.Deployment.Status, age(p.Deployment.CreatedAt), u)
	}
	return tw.Flush()
}

// ---- rollback ----

func cmdRollback(args []string) error {
	fs := flag.NewFlagSet("rollback", flag.ExitOnError)
	projectFlag := fs.String("project", "", "project name")
	detach := fs.Bool("detach", false, "don't wait for the switch")
	pos := parseFlags(fs, args)
	c, err := connect()
	if err != nil {
		return err
	}
	target := ""
	if len(pos) > 0 {
		target = pos[0]
	} else {
		// The newest previously-live production deployment.
		name, _, err := resolveProject(*projectFlag, ".")
		if err != nil {
			return err
		}
		var ds []deployment
		if err := c.do("GET", "/api/v1/projects/"+url.PathEscape(name)+"/deployments?limit=100", nil, &ds); err != nil {
			return err
		}
		for _, d := range ds {
			if d.Status == "superseded" && d.Environment == "production" {
				target = d.ID
				break
			}
		}
		if target == "" {
			return fmt.Errorf("%s has no earlier production deployment to roll back to", name)
		}
	}
	var dep deployment
	if err := c.do("POST", "/api/v1/deployments/"+url.PathEscape(target)+"/rollback", nil, &dep); err != nil {
		return err
	}
	fmt.Printf("Rolling back to %s (deployment %s)\n", target, dep.ID)
	if *detach {
		return nil
	}
	return followBuild(c, dep.ID)
}

// ---- domains ----

type domain struct {
	Hostname  string `json:"hostname"`
	Verified  bool   `json:"verified"`
	LastError string `json:"last_error"`
	DNS       []struct {
		Type, Name, Value string
	} `json:"dns"`
	DNSManaged bool `json:"dns_managed"`
}

func printDNS(d domain) {
	if d.DNSManaged {
		fmt.Println("This server uses a Cloudflare Tunnel: Parcel creates the DNS record in Cloudflare itself.")
		if d.LastError != "" {
			fmt.Println("It couldn't yet: " + d.LastError)
		}
		fmt.Println("Run `parcel domains verify " + d.Hostname + "` to try again now.")
		return
	}
	fmt.Println("Add one of these DNS records at your DNS provider:")
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "  TYPE\tNAME\tVALUE")
	for _, r := range d.DNS {
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", r.Type, r.Name, r.Value)
	}
	tw.Flush()
	fmt.Println("Parcel re-checks every few minutes; run `parcel domains verify " + d.Hostname + "` to check now.")
}

func cmdDomains(args []string) error {
	fs := flag.NewFlagSet("domains", flag.ExitOnError)
	projectFlag := fs.String("project", "", "project name")
	pos := parseFlags(fs, args)
	c, err := connect()
	if err != nil {
		return err
	}
	name, _, err := resolveProject(*projectFlag, ".")
	if err != nil {
		return err
	}
	base := "/api/v1/projects/" + url.PathEscape(name) + "/domains"
	sub := "ls"
	if len(pos) > 0 {
		sub = pos[0]
	}
	needHost := func() (string, error) {
		if len(pos) != 2 {
			return "", fmt.Errorf("usage: parcel domains %s <hostname>", sub)
		}
		return pos[1], nil
	}
	switch sub {
	case "ls", "list":
		var ds []domain
		if err := c.do("GET", base, nil, &ds); err != nil {
			return err
		}
		if len(ds) == 0 {
			fmt.Printf("No custom domains for %s. Add one with `parcel domains add www.example.com`.\n", name)
			return nil
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "DOMAIN\tSTATUS")
		for _, d := range ds {
			st := "✓ verified"
			if !d.Verified {
				st = "pending: " + truncate(d.LastError, 80)
			}
			fmt.Fprintf(tw, "%s\t%s\n", d.Hostname, st)
		}
		return tw.Flush()
	case "add":
		host, err := needHost()
		if err != nil {
			return err
		}
		var d domain
		if err := c.do("POST", base, map[string]string{"hostname": host}, &d); err != nil {
			return err
		}
		if d.Verified {
			fmt.Printf("✓ %s is verified and now serves %s.\n", d.Hostname, name)
			return nil
		}
		fmt.Printf("Added %s (not verified yet: %s)\n\n", d.Hostname, d.LastError)
		printDNS(d)
	case "verify":
		host, err := needHost()
		if err != nil {
			return err
		}
		var d domain
		if err := c.do("POST", base+"/"+url.PathEscape(host)+"/verify", nil, &d); err != nil {
			return err
		}
		if d.Verified {
			fmt.Printf("✓ %s is verified.\n", d.Hostname)
			return nil
		}
		fmt.Printf("✗ %s\n\n", d.LastError)
		printDNS(d)
		return errors.New("not verified yet")
	case "rm", "remove":
		host, err := needHost()
		if err != nil {
			return err
		}
		if err := c.do("DELETE", base+"/"+url.PathEscape(host), nil, nil); err != nil {
			return err
		}
		fmt.Printf("Removed %s\n", host)
	default:
		return fmt.Errorf("unknown domains command %q: use ls, add, verify or rm", sub)
	}
	return nil
}

// ---- git ----

func cmdGit(args []string) error {
	fs := flag.NewFlagSet("git", flag.ExitOnError)
	projectFlag := fs.String("project", "", "project name")
	branch := fs.String("branch", "", "production branch (default: keep current, initially main)")
	pos := parseFlags(fs, args)
	if len(pos) == 0 || (pos[0] == "connect" && len(pos) != 2) || (pos[0] != "connect" && pos[0] != "disconnect") {
		return errors.New("usage: parcel git connect <owner/repo> [--branch main] | parcel git disconnect")
	}
	c, err := connect()
	if err != nil {
		return err
	}
	name, _, err := resolveProject(*projectFlag, ".")
	if err != nil {
		return err
	}
	body := map[string]any{"repo": ""}
	if pos[0] == "connect" {
		body["repo"] = pos[1]
	}
	if *branch != "" {
		body["prod_branch"] = *branch
	}
	var p project
	if err := c.do("PATCH", "/api/v1/projects/"+url.PathEscape(name), body, &p); err != nil {
		return err
	}
	if p.RepoURL == "" {
		fmt.Printf("Disconnected %s from git.\n", name)
		return nil
	}
	fmt.Printf("Connected %s to github.com/%s.\n", name, p.RepoURL)
	fmt.Printf("  push to %s  → production deploy\n", p.ProdBranch)
	fmt.Println("  pull request → preview deploy with a PR comment")
	fmt.Println("Make sure the Parcel GitHub App is installed on the repository.")
	return nil
}
