package main

import (
	"flag"
	"fmt"
	"math"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"
)

// ---- users and tokens ----

const usersUsage = `People (owners only):
  parcel users                                 list users
  parcel users add <email> [--owner]           add someone; prints their API token once
  parcel users role <email> owner|member       change a role
  parcel users rm <email> [--yes]              remove someone and revoke their tokens
Members can deploy and manage projects and databases, but not people,
alert channels, the audit log or server upkeep, and can't delete databases.
`

func cmdUsers(args []string) error {
	sub := "ls"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("users "+sub, flag.ExitOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, usersUsage) }
	owner := fs.Bool("owner", false, "make them an owner")
	yes := fs.Bool("yes", false, "don't ask for confirmation")
	pos := parseFlags(fs, args)
	c, err := connect()
	if err != nil {
		return err
	}
	switch sub {
	case "ls", "list":
		var users []struct {
			Email      string `json:"email"`
			Role       string `json:"role"`
			Tokens     int    `json:"tokens"`
			CreatedAt  string `json:"created_at"`
			LastUsedAt string `json:"last_used_at"`
		}
		if err := c.do("GET", "/api/v1/users", nil, &users); err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "EMAIL\tROLE\tTOKENS\tLAST ACTIVE\tADDED")
		for _, u := range users {
			last := "never"
			if u.LastUsedAt != "" {
				last = age(u.LastUsedAt) + " ago"
			}
			fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s ago\n", u.Email, u.Role, u.Tokens, last, age(u.CreatedAt))
		}
		return tw.Flush()
	case "add", "invite":
		if len(pos) < 1 {
			return fmt.Errorf("usage: parcel users add <email> [--owner]")
		}
		role := "member"
		if *owner {
			role = "owner"
		}
		var resp struct {
			User struct {
				Email string `json:"email"`
				Role  string `json:"role"`
			} `json:"user"`
			Token string `json:"token"`
		}
		if err := c.do("POST", "/api/v1/users", map[string]string{"email": pos[0], "role": role}, &resp); err != nil {
			return err
		}
		fmt.Printf("✓ Added %s as %s. Send them this login command (the token won't be shown again):\n\n", resp.User.Email, resp.User.Role)
		fmt.Printf("  parcel login --server %s --token %s\n\n", c.server, resp.Token)
		fmt.Println("They can make more tokens for other machines with `parcel tokens create <name>`.")
		return nil
	case "role":
		if len(pos) < 2 || (pos[1] != "owner" && pos[1] != "member") {
			return fmt.Errorf("usage: parcel users role <email> owner|member")
		}
		if err := c.do("PATCH", "/api/v1/users/"+url.PathEscape(pos[0]), map[string]string{"role": pos[1]}, nil); err != nil {
			return err
		}
		fmt.Printf("✓ %s is now a %s.\n", pos[0], pos[1])
		return nil
	case "rm", "remove":
		if len(pos) < 1 {
			return fmt.Errorf("usage: parcel users rm <email>")
		}
		if !*yes && !confirm(fmt.Sprintf("Remove %s and revoke their tokens? Type the email to confirm: ", pos[0]), pos[0]) {
			return fmt.Errorf("not removed")
		}
		if err := c.do("DELETE", "/api/v1/users/"+url.PathEscape(pos[0]), nil, nil); err != nil {
			return err
		}
		fmt.Printf("✓ Removed %s.\n", pos[0])
		return nil
	case "help":
		fmt.Print(usersUsage)
		return nil
	}
	return fmt.Errorf("unknown users command %q (try parcel users help)", sub)
}

func cmdTokens(args []string) error {
	sub := "ls"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	c, err := connect()
	if err != nil {
		return err
	}
	switch sub {
	case "ls", "list":
		var toks []struct {
			ID         string `json:"id"`
			Name       string `json:"name"`
			CreatedAt  string `json:"created_at"`
			LastUsedAt string `json:"last_used_at"`
			Current    bool   `json:"current"`
		}
		if err := c.do("GET", "/api/v1/tokens", nil, &toks); err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tLAST USED\tCREATED")
		for _, t := range toks {
			last := "never"
			if t.LastUsedAt != "" {
				last = age(t.LastUsedAt) + " ago"
			}
			name := t.Name
			if t.Current {
				name += " (this one)"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s ago\n", t.ID, name, last, age(t.CreatedAt))
		}
		return tw.Flush()
	case "create", "new":
		if len(args) < 1 {
			return fmt.Errorf("usage: parcel tokens create <name>   (e.g. ci, laptop)")
		}
		var resp struct {
			Token string `json:"token"`
		}
		if err := c.do("POST", "/api/v1/tokens", map[string]string{"name": args[0]}, &resp); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Created token %q. It won't be shown again:\n", args[0])
		fmt.Println(resp.Token)
		return nil
	case "revoke", "rm":
		if len(args) < 1 {
			return fmt.Errorf("usage: parcel tokens revoke <id>")
		}
		if err := c.do("DELETE", "/api/v1/tokens/"+url.PathEscape(args[0]), nil, nil); err != nil {
			return err
		}
		fmt.Println("✓ Revoked.")
		return nil
	}
	return fmt.Errorf("unknown tokens command %q: use ls, create or revoke", sub)
}

func cmdAudit(args []string) error {
	fs := flag.NewFlagSet("audit", flag.ExitOnError)
	limit := fs.Int("limit", 50, "entries to show")
	parseFlags(fs, args)
	c, err := connect()
	if err != nil {
		return err
	}
	var entries []struct {
		At         string `json:"at"`
		Actor      string `json:"actor"`
		Action     string `json:"action"`
		Target     string `json:"target"`
		Status     int    `json:"status"`
		RemoteAddr string `json:"remote_addr"`
	}
	if err := c.do("GET", fmt.Sprintf("/api/v1/audit?limit=%d", *limit), nil, &entries); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "WHEN\tWHO\tACTION\tTARGET\tRESULT\tFROM")
	for _, e := range entries {
		result := "ok"
		if e.Status >= 400 {
			result = fmt.Sprintf("failed (%d)", e.Status)
		}
		fmt.Fprintf(tw, "%s ago\t%s\t%s\t%s\t%s\t%s\n", age(e.At), e.Actor, e.Action, orDash(e.Target), result, orDash(e.RemoteAddr))
	}
	return tw.Flush()
}

// ---- alerts ----

const alertsUsage = `Alerts (failed deploys, crash loops, out-of-memory, full disk, failed backups):
  parcel alerts                                recent alerts
  parcel alerts channels                       where alerts go (owners)
  parcel alerts add webhook|discord|slack <url> [--name n]
  parcel alerts add email <addresses> [--name n]   needs PARCEL_SMTP_* on the server
  parcel alerts test <name>                    send a test alert
  parcel alerts rm <name>
`

func cmdAlerts(args []string) error {
	sub := "ls"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("alerts "+sub, flag.ExitOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, alertsUsage) }
	name := fs.String("name", "", "channel name (default: the kind)")
	limit := fs.Int("limit", 30, "alerts to show")
	pos := parseFlags(fs, args)
	c, err := connect()
	if err != nil {
		return err
	}
	switch sub {
	case "ls", "list", "history":
		var list []struct {
			At        string `json:"at"`
			Level     string `json:"level"`
			Title     string `json:"title"`
			Delivered bool   `json:"delivered"`
			Error     string `json:"error"`
		}
		if err := c.do("GET", fmt.Sprintf("/api/v1/alerts?limit=%d", *limit), nil, &list); err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Println("No alerts yet.")
			return nil
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "WHEN\tLEVEL\tALERT\tSENT")
		for _, a := range list {
			sent := "yes"
			if !a.Delivered {
				sent = "no: " + truncate(a.Error, 50)
			}
			fmt.Fprintf(tw, "%s ago\t%s\t%s\t%s\n", age(a.At), a.Level, a.Title, sent)
		}
		return tw.Flush()
	case "channels":
		var chs []struct {
			Name, Kind, Target string
			CreatedAt          string `json:"created_at"`
		}
		if err := c.do("GET", "/api/v1/alerts/channels", nil, &chs); err != nil {
			return err
		}
		if len(chs) == 0 {
			fmt.Println("No alert channels. Add one with: parcel alerts add discord <webhook-url>")
			return nil
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tKIND\tTARGET")
		for _, ch := range chs {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", ch.Name, ch.Kind, ch.Target)
		}
		return tw.Flush()
	case "add":
		if len(pos) < 2 {
			return fmt.Errorf("usage: parcel alerts add webhook|discord|slack|email <target> [--name n]")
		}
		n := *name
		if n == "" {
			n = pos[0]
		}
		if err := c.do("POST", "/api/v1/alerts/channels", map[string]string{"name": n, "kind": pos[0], "target": pos[1]}, nil); err != nil {
			return err
		}
		fmt.Printf("✓ Alerts now go to %s. Check it works: parcel alerts test %s\n", n, n)
		return nil
	case "test":
		if len(pos) < 1 {
			return fmt.Errorf("usage: parcel alerts test <name>")
		}
		if err := c.do("POST", "/api/v1/alerts/channels/"+url.PathEscape(pos[0])+"/test", nil, nil); err != nil {
			return err
		}
		fmt.Printf("✓ Test alert delivered to %s.\n", pos[0])
		return nil
	case "rm", "remove":
		if len(pos) < 1 {
			return fmt.Errorf("usage: parcel alerts rm <name>")
		}
		if err := c.do("DELETE", "/api/v1/alerts/channels/"+url.PathEscape(pos[0]), nil, nil); err != nil {
			return err
		}
		fmt.Printf("✓ Removed %s.\n", pos[0])
		return nil
	case "help":
		fmt.Print(alertsUsage)
		return nil
	}
	return fmt.Errorf("unknown alerts command %q (try parcel alerts help)", sub)
}

// ---- metrics ----

type sample struct {
	TS         int64   `json:"ts"`
	CPU        float64 `json:"cpu"`
	MemBytes   int64   `json:"mem_bytes"`
	MemLimit   int64   `json:"mem_limit"`
	NetRx      float64 `json:"net_rx"`
	NetTx      float64 `json:"net_tx"`
	DiskUsed   int64   `json:"disk_used"`
	DiskTotal  int64   `json:"disk_total"`
	Containers int     `json:"containers"`
	Restarts   int     `json:"restarts"`
}

func cmdMetrics(args []string) error {
	fs := flag.NewFlagSet("metrics", flag.ExitOnError)
	projectFlag := fs.String("project", "", "one project's usage over time")
	db := fs.String("db", "", "one database's usage over time")
	host := fs.Bool("host", false, "the server's usage over time")
	rng := fs.String("range", "1h", "1h, 6h, 24h or 7d")
	parseFlags(fs, args)
	c, err := connect()
	if err != nil {
		return err
	}
	if *projectFlag == "" && *db == "" && !*host {
		return metricsSummary(c)
	}
	q := url.Values{"range": {*rng}, "scope": {"host"}}
	title := "Server"
	switch {
	case *projectFlag != "":
		q.Set("scope", "project")
		q.Set("ref", *projectFlag)
		title = "Project " + *projectFlag
	case *db != "":
		q.Set("scope", "service")
		q.Set("ref", *db)
		title = "Database " + *db
	}
	var m struct {
		Points []sample `json:"points"`
	}
	if err := c.do("GET", "/api/v1/metrics?"+q.Encode(), nil, &m); err != nil {
		return err
	}
	if len(m.Points) == 0 {
		fmt.Println("No samples yet: Parcel records usage every minute.")
		return nil
	}
	fmt.Printf("%s, last %s (%d samples)\n\n", title, *rng, len(m.Points))
	series := func(label string, f func(sample) float64, format func(float64) string) {
		vals := make([]float64, len(m.Points))
		for i, p := range m.Points {
			vals[i] = f(p)
		}
		lo, hi, sum := math.Inf(1), math.Inf(-1), 0.0
		for _, v := range vals {
			lo, hi, sum = math.Min(lo, v), math.Max(hi, v), sum+v
		}
		fmt.Printf("  %-8s %s  now %s · avg %s · max %s\n", label, spark(vals, 40),
			format(vals[len(vals)-1]), format(sum/float64(len(vals))), format(hi))
	}
	cores := func(v float64) string { return fmt.Sprintf("%.2f", v) }
	bytesF := func(v float64) string { return humanBytes(int64(v)) }
	rate := func(v float64) string { return humanBytes(int64(v)) + "/s" }
	series("CPU", func(p sample) float64 { return p.CPU }, cores)
	series("Memory", func(p sample) float64 { return float64(p.MemBytes) }, bytesF)
	if q.Get("scope") == "host" {
		series("Disk", func(p sample) float64 { return float64(p.DiskUsed) }, bytesF)
	} else {
		series("Net in", func(p sample) float64 { return p.NetRx }, rate)
		series("Net out", func(p sample) float64 { return p.NetTx }, rate)
	}
	restarts := 0
	for _, p := range m.Points {
		restarts += p.Restarts
	}
	last := m.Points[len(m.Points)-1]
	if last.MemLimit > 0 {
		label := "limit"
		if q.Get("scope") == "host" {
			label = "total RAM"
		}
		fmt.Printf("\n  Memory %s: %s", label, humanBytes(last.MemLimit))
	}
	if q.Get("scope") == "host" && last.DiskTotal > 0 {
		fmt.Printf(" · disk: %s", humanBytes(last.DiskTotal))
	}
	if restarts > 0 {
		fmt.Printf("\n  Restarts in this period: %d", restarts)
	}
	fmt.Println()
	return nil
}

// spark draws values as a Unicode sparkline of at most width cells.
func spark(vals []float64, width int) string {
	if len(vals) > width {
		// Average down to width buckets.
		out := make([]float64, width)
		for i := range out {
			a, b := i*len(vals)/width, (i+1)*len(vals)/width
			s := 0.0
			for _, v := range vals[a:b] {
				s += v
			}
			out[i] = s / float64(b-a)
		}
		vals = out
	}
	bars := []rune("▁▂▃▄▅▆▇█")
	hi := 0.0
	for _, v := range vals {
		hi = math.Max(hi, v)
	}
	var b strings.Builder
	for _, v := range vals {
		i := 0
		if hi > 0 {
			i = int(v / hi * float64(len(bars)-1))
		}
		b.WriteRune(bars[i])
	}
	return b.String()
}

func metricsSummary(c *client) error {
	var s struct {
		Host     *sample `json:"host"`
		Projects []struct {
			Name   string `json:"name"`
			Sample sample `json:"sample"`
		} `json:"projects"`
		Services []struct {
			Name   string `json:"name"`
			Kind   string `json:"kind"`
			Sample sample `json:"sample"`
		} `json:"services"`
	}
	if err := c.do("GET", "/api/v1/metrics/summary", nil, &s); err != nil {
		return err
	}
	if s.Host != nil {
		fmt.Print("Server: ")
		if s.Host.MemLimit > 0 { // CPU and memory need Linux's /proc
			fmt.Printf("CPU %.2f cores · memory %s · ", s.Host.CPU, usageText(s.Host.MemBytes, s.Host.MemLimit))
		}
		fmt.Print("disk")
		fmt.Printf(" %s", usageText(s.Host.DiskUsed, s.Host.DiskTotal))
		fmt.Print("\n\n")
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tTYPE\tCPU\tMEMORY\tNET IN/OUT\tCONTAINERS")
	row := func(name, kind string, p sample) {
		fmt.Fprintf(tw, "%s\t%s\t%.2f\t%s\t%s / %s\t%d\n", name, kind, p.CPU, usageText(p.MemBytes, p.MemLimit),
			humanBytes(int64(p.NetRx))+"/s", humanBytes(int64(p.NetTx))+"/s", p.Containers)
	}
	for _, p := range s.Projects {
		row(p.Name, "app", p.Sample)
	}
	for _, d := range s.Services {
		row(d.Name, d.Kind, d.Sample)
	}
	tw.Flush()
	if len(s.Projects)+len(s.Services) == 0 {
		fmt.Println("(nothing running)")
	}
	fmt.Println("\nOver time: parcel metrics --project <name> | --db <name> | --host  [--range 24h]")
	return nil
}

func usageText(used, total int64) string {
	if total <= 0 {
		return humanBytes(used)
	}
	return fmt.Sprintf("%s / %s (%.0f%%)", humanBytes(used), humanBytes(total), float64(used)/float64(total)*100)
}

// ---- system ----

func cmdSystem(args []string) error {
	sub := "info"
	if len(args) > 0 {
		sub = args[0]
	}
	c, err := connect()
	if err != nil {
		return err
	}
	switch sub {
	case "info", "status":
	case "prune":
		fmt.Println("Removing unused images, old build cache and expired records (this can take a minute)…")
		var r struct {
			ImagesRemoved  []string `json:"images_removed"`
			BytesReclaimed int64    `json:"bytes_reclaimed"`
			FilesRemoved   int      `json:"files_removed"`
			OrphanVolumes  []string `json:"orphan_volumes"`
			Errors         []string `json:"errors"`
		}
		old := c.http.Timeout
		c.http.Timeout = 15 * time.Minute
		err := c.do("POST", "/api/v1/system/prune", nil, &r)
		c.http.Timeout = old
		if err != nil {
			return err
		}
		fmt.Printf("✓ Freed %s: %d images, %d stale files.\n", humanBytes(r.BytesReclaimed), len(r.ImagesRemoved), r.FilesRemoved)
		for _, v := range r.OrphanVolumes {
			fmt.Printf("  Volume %s belongs to no database; remove it with `docker volume rm %s` if you don't need it.\n", v, v)
		}
		for _, e := range r.Errors {
			fmt.Println("  warning: " + e)
		}
		return nil
	default:
		return fmt.Errorf("unknown system command %q: use info or prune", sub)
	}

	var s struct {
		Version string `json:"version"`
		Commit  string `json:"commit"`
		Update  *struct {
			Latest *struct {
				Version string `json:"version"`
				URL     string `json:"url"`
			} `json:"latest"`
			Available bool   `json:"available"`
			Disabled  bool   `json:"disabled"`
			Error     string `json:"error"`
		} `json:"update"`
		Host *struct {
			NCPU          int    `json:"NCPU"`
			MemTotal      int64  `json:"MemTotal"`
			ServerVersion string `json:"ServerVersion"`
		} `json:"host"`
		Usage  *sample `json:"usage"`
		Tunnel *struct {
			State       string            `json:"state"`
			Connections int               `json:"connections"`
			Container   string            `json:"container"`
			DNSErrors   map[string]string `json:"dns_errors"`
			Error       string            `json:"error"`
		} `json:"tunnel"`
		Upkeep *struct {
			FinishedAt     string   `json:"finished_at"`
			BytesReclaimed int64    `json:"bytes_reclaimed"`
			OrphanVolumes  []string `json:"orphan_volumes"`
		} `json:"upkeep"`
		Email bool `json:"email_alerts"`
	}
	if err := c.do("GET", "/api/v1/system", nil, &s); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintf(tw, "Server\t%s\n", c.server)
	fmt.Fprintf(tw, "Version\tparceld %s (%s)\n", s.Version, s.Commit)
	if u := s.Update; u != nil {
		switch {
		case u.Disabled:
			fmt.Fprintln(tw, "Updates\tnot checked (dev build, or PARCEL_UPDATE_CHECK=off)")
		case u.Available && u.Latest != nil:
			fmt.Fprintf(tw, "Updates\t%s available: run `sudo parceld update` on the server (%s)\n", u.Latest.Version, u.Latest.URL)
		case u.Error != "":
			fmt.Fprintf(tw, "Updates\tcouldn't check: %s\n", u.Error)
		case u.Latest != nil:
			fmt.Fprintln(tw, "Updates\tup to date")
		}
	}
	if h := s.Host; h != nil {
		fmt.Fprintf(tw, "Machine\t%d CPUs, %s RAM, Docker %s\n", h.NCPU, humanBytes(h.MemTotal), h.ServerVersion)
	}
	if u := s.Usage; u != nil {
		fmt.Fprint(tw, "Usage\t")
		if u.MemLimit > 0 {
			fmt.Fprintf(tw, "CPU %.2f cores · memory %s · ", u.CPU, usageText(u.MemBytes, u.MemLimit))
		}
		fmt.Fprintf(tw, "disk %s\n", usageText(u.DiskUsed, u.DiskTotal))
	}
	if t := s.Tunnel; t != nil {
		fmt.Fprintf(tw, "Tunnel\t%s, %d connections, cloudflared %s\n", t.State, t.Connections, t.Container)
		if t.Error != "" {
			fmt.Fprintf(tw, "\t%s\n", t.Error)
		}
		for h, e := range t.DNSErrors {
			fmt.Fprintf(tw, "\t%s: %s\n", h, e)
		}
	}
	email := "webhook, Discord, Slack"
	if s.Email {
		email += ", email"
	}
	fmt.Fprintf(tw, "Alerts\t%s (see `parcel alerts channels`)\n", email)
	if k := s.Upkeep; k != nil {
		fmt.Fprintf(tw, "Upkeep\tlast run %s ago, freed %s\n", age(k.FinishedAt), humanBytes(k.BytesReclaimed))
		for _, v := range k.OrphanVolumes {
			fmt.Fprintf(tw, "\tvolume %s belongs to no database\n", v)
		}
	} else {
		fmt.Fprintln(tw, "Upkeep\truns daily; `parcel system prune` runs it now")
	}
	return tw.Flush()
}
