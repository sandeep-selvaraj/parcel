package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"
)

const dbUsage = `Managed databases:
  parcel db                                    list databases
  parcel db create <name> --kind postgres|mysql|redis [--version tag] [--memory MB]
                   [--backup-every hours] [--keep n] [--link project] [--detach]
  parcel db info <name>                        status, links and backups
  parcel db url <name>                         print the connection URL (contains the password)
  parcel db link <name> [--project p] [--prefix ANALYTICS_] [--scope all|production|preview]
  parcel db unlink <name> [--project p]
  parcel db set <name> [--backup-every hours] [--keep n]
  parcel db backup <name> [--detach]           back up now
  parcel db backups <name>                     list backups
  parcel db restore <name> <backup-id> [--yes] replace the data with a backup
  parcel db download <name> <backup-id> [-o file]
  parcel db retry <name>                       start a failed database again
  parcel db rm <name> [--force] [--yes]        delete it, its data and its backups
`

type service struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	Kind                string `json:"kind"`
	Version             string `json:"version"`
	Status              string `json:"status"`
	Error               string `json:"error"`
	Host                string `json:"host"`
	Port                int    `json:"port"`
	EnvVar              string `json:"env_var"`
	BackupIntervalHours int    `json:"backup_interval_hours"`
	BackupKeep          int    `json:"backup_keep"`
	CreatedAt           string `json:"created_at"`
	Links               []struct {
		ProjectName string `json:"project"`
		EnvPrefix   string `json:"env_prefix"`
		Scope       string `json:"scope"`
	} `json:"links"`
}

type backup struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	Trigger   string `json:"trigger"`
	Local     bool   `json:"local"`
	SizeBytes int64  `json:"size_bytes"`
	RemoteKey string `json:"remote_key"`
	Error     string `json:"error"`
	CreatedAt string `json:"created_at"`
}

func svcPath(name string, rest ...string) string {
	p := "/api/v1/services/" + url.PathEscape(name)
	for _, r := range rest {
		p += "/" + url.PathEscape(r)
	}
	return p
}

func cmdDB(args []string) error {
	sub := "ls"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("db "+sub, flag.ExitOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, dbUsage) }
	kind := fs.String("kind", "", "postgres, mysql or redis")
	version := fs.String("version", "", "image tag (default: a current stable release)")
	memory := fs.Int("memory", 0, "memory limit in MB")
	every := fs.Int("backup-every", -1, "hours between automatic backups (0 disables)")
	keep := fs.Int("keep", 0, "backups to keep")
	linkTo := fs.String("link", "", "link to this project after creating")
	projectFlag := fs.String("project", "", "project name")
	prefix := fs.String("prefix", "", "env var prefix, e.g. ANALYTICS_ for ANALYTICS_DATABASE_URL")
	scope := fs.String("scope", "all", "deployments that get the URL: all, production or preview")
	detach := fs.Bool("detach", false, "don't wait")
	yes := fs.Bool("yes", false, "don't ask for confirmation")
	force := fs.Bool("force", false, "delete even if projects are linked")
	out := fs.String("o", "", "output file")
	pos := parseFlags(fs, args)

	c, err := connect()
	if err != nil {
		return err
	}
	needName := func(n int) error {
		if len(pos) < n {
			return fmt.Errorf("usage: parcel db %s <name>%s", sub, strings.Repeat(" <backup-id>", n-1))
		}
		return nil
	}

	switch sub {
	case "ls", "list":
		var svs []service
		if err := c.do("GET", "/api/v1/services", nil, &svs); err != nil {
			return err
		}
		if len(svs) == 0 {
			fmt.Println("No databases yet. Create one: parcel db create main --kind postgres")
			return nil
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tKIND\tSTATUS\tLINKED TO\tBACKUPS")
		for _, s := range svs {
			var linked []string
			for _, l := range s.Links {
				linked = append(linked, l.ProjectName)
			}
			fmt.Fprintf(tw, "%s\t%s:%s\t%s\t%s\t%s\n", s.Name, s.Kind, s.Version, statusText(s),
				orDash(strings.Join(linked, ", ")), backupPolicy(s))
		}
		return tw.Flush()

	case "create":
		if err := needName(1); err != nil {
			return err
		}
		if *kind == "" {
			return errors.New("--kind is required: postgres, mysql or redis")
		}
		body := map[string]any{"name": pos[0], "kind": *kind}
		if *version != "" {
			body["version"] = *version
		}
		if *memory > 0 {
			body["memory_limit_mb"] = *memory
		}
		if *every >= 0 {
			body["backup_interval_hours"] = *every
		}
		if *keep > 0 {
			body["backup_keep"] = *keep
		}
		var s service
		if err := c.do("POST", "/api/v1/services", body, &s); err != nil {
			return err
		}
		fmt.Printf("Creating %s (%s:%s)…\n", s.Name, s.Kind, s.Version)
		if *linkTo != "" {
			if err := c.do("POST", svcPath(s.Name, "links"), map[string]string{"project": *linkTo, "scope": "all"}, nil); err != nil {
				return fmt.Errorf("created, but linking failed: %w", err)
			}
			fmt.Printf("Linked to %s as %s\n", *linkTo, s.EnvVar)
		}
		if *detach {
			fmt.Printf("Check progress with: parcel db info %s\n", s.Name)
			return nil
		}
		s, err := waitService(c, s.Name)
		if err != nil {
			return err
		}
		fmt.Printf("✓ %s is running. Apps reach it at %s:%d.\n", s.Name, s.Host, s.Port)
		if *linkTo != "" {
			fmt.Printf("Apply to %s with: parcel redeploy --project %s\n", *linkTo, *linkTo)
		} else {
			fmt.Printf("Give a project its %s with: parcel db link %s --project <name>\n", s.EnvVar, s.Name)
		}
		return nil

	case "info", "show":
		if err := needName(1); err != nil {
			return err
		}
		var s service
		if err := c.do("GET", svcPath(pos[0]), nil, &s); err != nil {
			return err
		}
		var bs []backup
		if err := c.do("GET", svcPath(pos[0], "backups"), nil, &bs); err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintf(tw, "Name:\t%s\n", s.Name)
		fmt.Fprintf(tw, "Kind:\t%s:%s\n", s.Kind, s.Version)
		fmt.Fprintf(tw, "Status:\t%s\n", statusText(s))
		fmt.Fprintf(tw, "Address:\t%s:%d (on the parcel network)\n", s.Host, s.Port)
		fmt.Fprintf(tw, "Backups:\t%s\n", backupPolicy(s))
		if len(s.Links) == 0 {
			fmt.Fprintf(tw, "Linked to:\t-\n")
		}
		for i, l := range s.Links {
			label := ""
			if i == 0 {
				label = "Linked to:"
			}
			fmt.Fprintf(tw, "%s\t%s (%s%s, %s)\n", label, l.ProjectName, l.EnvPrefix, s.EnvVar, l.Scope)
		}
		tw.Flush()
		if len(bs) > 0 {
			fmt.Println()
			printBackups(bs)
		}
		return nil

	case "url":
		if err := needName(1); err != nil {
			return err
		}
		var cr struct{ URL string }
		if err := c.do("GET", svcPath(pos[0], "credentials"), nil, &cr); err != nil {
			return err
		}
		fmt.Println(cr.URL)
		return nil

	case "link", "unlink":
		if err := needName(1); err != nil {
			return err
		}
		name, _, err := resolveProject(*projectFlag, ".")
		if err != nil {
			return err
		}
		if sub == "unlink" {
			if err := c.do("DELETE", svcPath(pos[0], "links", name), nil, nil); err != nil {
				return err
			}
			fmt.Printf("Unlinked %s from %s. Apply with: parcel redeploy --project %s\n", pos[0], name, name)
			return nil
		}
		var s service
		if err := c.do("POST", svcPath(pos[0], "links"),
			map[string]string{"project": name, "env_prefix": *prefix, "scope": *scope}, &s); err != nil {
			return err
		}
		fmt.Printf("Linked %s to %s: %s deployments get %s%s.\n", s.Name, name, *scope, *prefix, s.EnvVar)
		if *scope != "production" {
			fmt.Println("Note: previews share this database. Use --scope production to keep them out.")
		}
		fmt.Printf("Apply with: parcel redeploy --project %s\n", name)
		return nil

	case "set":
		if err := needName(1); err != nil {
			return err
		}
		body := map[string]any{}
		if *every >= 0 {
			body["backup_interval_hours"] = *every
		}
		if *keep > 0 {
			body["backup_keep"] = *keep
		}
		if len(body) == 0 {
			return errors.New("nothing to change; pass --backup-every and/or --keep")
		}
		var s service
		if err := c.do("PATCH", svcPath(pos[0]), body, &s); err != nil {
			return err
		}
		fmt.Printf("%s backups: %s\n", s.Name, backupPolicy(s))
		return nil

	case "backup":
		if err := needName(1); err != nil {
			return err
		}
		var b backup
		if err := c.do("POST", svcPath(pos[0], "backups"), nil, &b); err != nil {
			return err
		}
		fmt.Printf("Backing up %s (%s)…\n", pos[0], b.ID)
		if *detach {
			return nil
		}
		for b.Status == "running" {
			time.Sleep(time.Second)
			var bs []backup
			if err := c.do("GET", svcPath(pos[0], "backups"), nil, &bs); err != nil {
				return err
			}
			found := false
			for _, x := range bs {
				if x.ID == b.ID {
					b, found = x, true
				}
			}
			if !found {
				return errors.New("backup disappeared; check `parcel db backups`")
			}
		}
		if b.Status != "done" {
			return fmt.Errorf("backup failed: %s", b.Error)
		}
		where := "local"
		if b.RemoteKey != "" {
			where += " + offsite"
		}
		fmt.Printf("✓ %s (%s, %s)\n", b.ID, humanBytes(b.SizeBytes), where)
		if b.Error != "" {
			fmt.Println("  warning:", b.Error)
		}
		return nil

	case "backups":
		if err := needName(1); err != nil {
			return err
		}
		var bs []backup
		if err := c.do("GET", svcPath(pos[0], "backups"), nil, &bs); err != nil {
			return err
		}
		if len(bs) == 0 {
			fmt.Printf("No backups of %s yet. Make one: parcel db backup %s\n", pos[0], pos[0])
			return nil
		}
		printBackups(bs)
		return nil

	case "restore":
		if err := needName(2); err != nil {
			return err
		}
		if !*yes && !confirm(fmt.Sprintf("This replaces %s's current data with backup %s.\n"+
			"A safety backup of the current data is taken first.\nType the database name to continue: ", pos[0], pos[1]), pos[0]) {
			return errors.New("cancelled")
		}
		fmt.Println("Taking a safety backup, then restoring…")
		var res struct {
			Safety backup `json:"safety_backup"`
		}
		if err := c.do("POST", svcPath(pos[0], "backups", pos[1], "restore"), nil, &res); err != nil {
			return err
		}
		fmt.Printf("✓ Restored %s from %s.\n", pos[0], pos[1])
		fmt.Printf("  The data from before is in %s: parcel db restore %s %s\n", res.Safety.ID, pos[0], res.Safety.ID)
		return nil

	case "download":
		if err := needName(2); err != nil {
			return err
		}
		resp, err := c.request(c.stream, "GET", svcPath(pos[0], "backups", pos[1], "download"), "", nil)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		dst := *out
		if dst == "" {
			dst = filenameFrom(resp.Header.Get("Content-Disposition"), pos[1]+".backup")
		}
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		n, err := io.Copy(f, resp.Body)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(dst)
			return err
		}
		fmt.Printf("Saved %s (%s)\n", dst, humanBytes(n))
		return nil

	case "retry":
		if err := needName(1); err != nil {
			return err
		}
		if err := c.do("POST", svcPath(pos[0], "retry"), nil, nil); err != nil {
			return err
		}
		s, err := waitService(c, pos[0])
		if err != nil {
			return err
		}
		fmt.Printf("✓ %s is running.\n", s.Name)
		return nil

	case "rm", "remove", "delete":
		if err := needName(1); err != nil {
			return err
		}
		if !*yes && !confirm(fmt.Sprintf("This permanently deletes %s, all its data and all its backups (local and offsite).\n"+
			"Type the database name to continue: ", pos[0]), pos[0]) {
			return errors.New("cancelled")
		}
		path := svcPath(pos[0])
		if *force {
			path += "?force=true"
		}
		if err := c.do("DELETE", path, nil, nil); err != nil {
			return err
		}
		fmt.Printf("Deleted %s.\n", pos[0])
		return nil
	}
	fmt.Fprint(os.Stderr, dbUsage)
	return fmt.Errorf("unknown db command %q", sub)
}

// waitService polls until the service leaves the creating state.
func waitService(c *client, name string) (service, error) {
	deadline := time.Now().Add(15 * time.Minute)
	for {
		var s service
		if err := c.do("GET", svcPath(name), nil, &s); err != nil {
			return s, err
		}
		switch s.Status {
		case "running":
			return s, nil
		case "failed":
			return s, fmt.Errorf("%s failed to start: %s", name, s.Error)
		}
		if time.Now().After(deadline) {
			return s, fmt.Errorf("%s is still starting; check `parcel db info %s`", name, name)
		}
		time.Sleep(2 * time.Second)
	}
}

func statusText(s service) string {
	if s.Status == "failed" && s.Error != "" {
		return "failed: " + truncate(s.Error, 60)
	}
	return s.Status
}

func backupPolicy(s service) string {
	if s.BackupIntervalHours == 0 {
		return fmt.Sprintf("manual only, keep %d", s.BackupKeep)
	}
	return fmt.Sprintf("every %dh, keep %d", s.BackupIntervalHours, s.BackupKeep)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func printBackups(bs []backup) {
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "BACKUP\tSTATUS\tTRIGGER\tAGE\tSIZE\tWHERE")
	for _, b := range bs {
		where := []string{}
		if b.Local {
			where = append(where, "local")
		}
		if b.RemoteKey != "" {
			where = append(where, "offsite")
		}
		status := b.Status
		if b.Status == "failed" {
			status = "failed: " + truncate(b.Error, 50)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", b.ID, status, b.Trigger, age(b.CreatedAt),
			humanBytes(b.SizeBytes), orDash(strings.Join(where, "+")))
	}
	tw.Flush()
}

// confirm asks the user to type want; it fails closed without a terminal.
func confirm(prompt, want string) bool {
	fmt.Fprint(os.Stderr, prompt)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		fmt.Fprintln(os.Stderr, "\n(no input; pass --yes to skip this prompt)")
		return false
	}
	return strings.TrimSpace(line) == want
}

var dispositionRE = regexp.MustCompile(`filename="([A-Za-z0-9._-]+)"`)

func filenameFrom(disposition, fallback string) string {
	if m := dispositionRE.FindStringSubmatch(disposition); m != nil {
		return m[1]
	}
	return fallback
}

// ---- redeploy ----

func cmdRedeploy(args []string) error {
	fs := flag.NewFlagSet("redeploy", flag.ExitOnError)
	projectFlag := fs.String("project", "", "project name")
	preview := fs.String("preview", "", "redeploy this preview instead of production")
	detach := fs.Bool("detach", false, "don't wait")
	parseFlags(fs, args)
	c, err := connect()
	if err != nil {
		return err
	}
	name, _, err := resolveProject(*projectFlag, ".")
	if err != nil {
		return err
	}
	path := "/api/v1/projects/" + url.PathEscape(name) + "/redeploy"
	if *preview != "" {
		path += "?preview=" + url.QueryEscape(*preview)
	}
	var dep deployment
	if err := c.do("POST", path, nil, &dep); err != nil {
		return err
	}
	fmt.Printf("Redeploying %s with current env vars and databases (deployment %s, no rebuild)\n", name, dep.ID)
	if *detach {
		return nil
	}
	return followBuild(c, dep.ID)
}
