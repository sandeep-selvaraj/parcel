// Package alerts sends notifications about trouble (failed deploys,
// crash loops, full disks, failed backups) to webhooks, Discord, Slack
// and email.
//
// Alerts with the same key are rate-limited: after one is sent, repeats
// are dropped for Cooldown. A "resolved" alert is only sent if the key's
// last alert wasn't already resolved, so recoveries aren't announced for
// problems nobody heard about.
package alerts

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// Event names.
const (
	EventDeployFailed = "deploy_failed"
	EventCrashLoop    = "crash_loop"
	EventOOM          = "out_of_memory"
	EventDiskFull     = "disk_full"
	EventBackupFailed = "backup_failed"
	EventTest         = "test"
)

// Event is something worth telling people about.
type Event struct {
	Event string // one of the Event* names
	// Key groups repeats of the same problem, e.g. "crash:<project>".
	Key   string
	Level string // store.Level*
	Title string
	Body  string
	// Link, if set, points at the relevant dashboard page.
	Link string
	// Cooldown overrides the Notifier's for this event (e.g. a few
	// seconds, so every failed deploy alerts).
	Cooldown time.Duration
}

// SMTP configures email delivery.
type SMTP struct {
	Host     string
	Port     int // 465 = implicit TLS; anything else uses STARTTLS when offered
	Username string
	Password string
	From     string
}

// Enabled reports whether email can be sent.
func (s SMTP) Enabled() bool { return s.Host != "" && s.From != "" }

// Notifier delivers alerts to every configured channel.
type Notifier struct {
	Store *store.Store
	Box   store.Sealer
	SMTP  SMTP
	HTTP  *http.Client
	// Cooldown drops repeats of a key for this long (default 1h).
	Cooldown time.Duration
	// DashboardURL is prepended to relative event links.
	DashboardURL string
	Log          *slog.Logger
	// Now is the clock (tests).
	Now func() time.Time

	mu sync.Mutex // serialises the cooldown check-and-record
	wg sync.WaitGroup
}

func (n *Notifier) now() time.Time {
	if n.Now != nil {
		return n.Now()
	}
	return time.Now()
}

func (n *Notifier) client() *http.Client {
	if n.HTTP != nil {
		return n.HTTP
	}
	return &http.Client{Timeout: 15 * time.Second}
}

// Notify records ev and delivers it in the background, unless the
// cooldown suppresses it. It reports whether the alert was raised.
func (n *Notifier) Notify(ctx context.Context, ev Event) bool {
	ctx = context.WithoutCancel(ctx)
	if ev.Level == "" {
		ev.Level = store.LevelCritical
	}
	n.mu.Lock()
	id, ok := n.record(ctx, ev)
	n.mu.Unlock()
	if !ok {
		return false
	}
	n.Log.Warn("alert", "event", ev.Event, "level", ev.Level, "title", ev.Title)
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		n.deliver(ctx, id, ev)
	}()
	return true
}

// record stores the alert if it isn't suppressed.
func (n *Notifier) record(ctx context.Context, ev Event) (int64, bool) {
	last, err := n.Store.LastAlert(ctx, ev.Key)
	switch {
	case errors.Is(err, store.ErrNotFound):
		if ev.Level == store.LevelResolved {
			return 0, false // nothing to resolve
		}
	case err != nil:
		n.Log.Error("read alert history", "err", err)
	case ev.Level == store.LevelResolved:
		if last.Level == store.LevelResolved {
			return 0, false
		}
	default:
		cooldown := ev.Cooldown
		if cooldown == 0 {
			cooldown = n.Cooldown
		}
		if cooldown == 0 {
			cooldown = time.Hour
		}
		recent, err := n.Store.AlertedSince(ctx, ev.Key, n.now().Add(-cooldown))
		if err == nil && recent && last.Level != store.LevelResolved {
			return 0, false
		}
	}
	id, err := n.Store.AddAlert(ctx, store.Alert{Event: ev.Event, Key: ev.Key, Level: ev.Level, Title: ev.Title, Body: ev.Body})
	if err != nil {
		n.Log.Error("record alert", "err", err)
		return 0, false
	}
	return id, true
}

func (n *Notifier) deliver(ctx context.Context, id int64, ev Event) {
	chs, err := n.Store.ListAlertChannels(ctx, n.Box)
	if err != nil {
		n.Log.Error("list alert channels", "err", err)
		_ = n.Store.FinishAlert(ctx, id, false, err.Error())
		return
	}
	if len(chs) == 0 {
		_ = n.Store.FinishAlert(ctx, id, false, "no alert channels configured")
		return
	}
	var errs []string
	for _, ch := range chs {
		var err error
		for attempt := 0; attempt < 3; attempt++ {
			if attempt > 0 {
				time.Sleep(time.Duration(attempt) * 5 * time.Second)
			}
			if err = n.Send(ctx, ch, ev); err == nil {
				break
			}
		}
		if err != nil {
			n.Log.Warn("alert delivery failed", "channel", ch.Name, "err", err)
			errs = append(errs, ch.Name+": "+err.Error())
		}
	}
	_ = n.Store.FinishAlert(ctx, id, len(errs) < len(chs), strings.Join(errs, "; "))
}

// Wait blocks until in-flight deliveries finish.
func (n *Notifier) Wait() { n.wg.Wait() }

// Send delivers ev to one channel now.
func (n *Notifier) Send(ctx context.Context, ch store.AlertChannel, ev Event) error {
	link := ev.Link
	if link != "" && strings.HasPrefix(link, "/") && n.DashboardURL != "" {
		link = strings.TrimSuffix(n.DashboardURL, "/") + link
	}
	switch ch.Kind {
	case store.ChannelWebhook:
		return n.postJSON(ctx, ch.Target, map[string]any{
			"event": ev.Event, "level": ev.Level, "key": ev.Key,
			"title": ev.Title, "body": ev.Body, "link": link,
			"at": n.now().UTC().Format(time.RFC3339),
		})
	case store.ChannelDiscord:
		return n.postJSON(ctx, ch.Target, map[string]any{
			"content":          truncate(chatText(ev, link, "**%s**"), 2000),
			"allowed_mentions": map[string]any{"parse": []string{}},
		})
	case store.ChannelSlack:
		return n.postJSON(ctx, ch.Target, map[string]any{"text": truncate(chatText(ev, link, "*%s*"), 3000)})
	case store.ChannelEmail:
		return n.sendEmail(ctx, ch.Target, ev, link)
	}
	return fmt.Errorf("unknown channel kind %q", ch.Kind)
}

func icon(level string) string {
	switch level {
	case store.LevelCritical:
		return "🔴"
	case store.LevelWarning:
		return "🟠"
	case store.LevelResolved:
		return "✅"
	}
	return "ℹ️"
}

func chatText(ev Event, link, bold string) string {
	var b strings.Builder
	b.WriteString(icon(ev.Level) + " " + fmt.Sprintf(bold, ev.Title))
	if ev.Body != "" {
		b.WriteString("\n" + ev.Body)
	}
	if link != "" {
		b.WriteString("\n" + link)
	}
	return b.String()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n - 1
	for cut > 0 && !utf8Start(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

func (n *Notifier) postJSON(ctx context.Context, target string, body any) error {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "parcel-alerts")
	resp, err := n.client().Do(req)
	if err != nil {
		return redactURL(err, target)
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s answered %s: %s", hostOf(target), resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

// Webhook URLs embed their secret, so errors only name the host.
func redactURL(err error, target string) error {
	var uerr *url.Error
	if errors.As(err, &uerr) {
		return fmt.Errorf("%s: %w", hostOf(target), uerr.Err)
	}
	return err
}

func hostOf(target string) string {
	if u, err := url.Parse(target); err == nil && u.Host != "" {
		return u.Host
	}
	return "webhook"
}

// MaskTarget shows a channel's target without its secret part.
func MaskTarget(kind, target string) string {
	if kind == store.ChannelEmail {
		return target
	}
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		return "(invalid URL)"
	}
	return u.Scheme + "://" + u.Host + "/…"
}

// ValidateTarget checks a channel's target before it is saved.
func ValidateTarget(kind, target string, smtpOK bool) error {
	switch kind {
	case store.ChannelWebhook, store.ChannelDiscord, store.ChannelSlack:
		u, err := url.Parse(target)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return fmt.Errorf("target must be an http(s) URL")
		}
		if kind == store.ChannelDiscord && u.Scheme != "https" {
			return fmt.Errorf("Discord webhook URLs start with https://discord.com/api/webhooks/")
		}
	case store.ChannelEmail:
		if !smtpOK {
			return fmt.Errorf("email alerts need SMTP settings on the server (PARCEL_SMTP_HOST and PARCEL_SMTP_FROM)")
		}
		if _, err := mail.ParseAddressList(target); err != nil {
			return fmt.Errorf("target must be email addresses, comma separated: %v", err)
		}
	default:
		return fmt.Errorf("unknown kind %q: use webhook, discord, slack or email", kind)
	}
	return nil
}

func (n *Notifier) sendEmail(ctx context.Context, to string, ev Event, link string) error {
	if !n.SMTP.Enabled() {
		return errors.New("SMTP isn't configured on the server")
	}
	rcpts, err := mail.ParseAddressList(to)
	if err != nil {
		return err
	}
	from, err := mail.ParseAddress(n.SMTP.From)
	if err != nil {
		return fmt.Errorf("PARCEL_SMTP_FROM: %w", err)
	}
	var addrs, heads []string
	for _, r := range rcpts {
		addrs = append(addrs, r.Address)
		heads = append(heads, r.String())
	}
	body := ev.Body
	if link != "" {
		body += "\n\n" + link
	}
	subject := strings.NewReplacer("\r", " ", "\n", " ").Replace("[Parcel] " + ev.Title)
	var msg bytes.Buffer
	fmt.Fprintf(&msg, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\n", from.String(), strings.Join(heads, ", "),
		mime(subject), n.now().Format(time.RFC1123Z))
	fmt.Fprintf(&msg, "Message-ID: <%d.parcel@%s>\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n",
		n.now().UnixNano(), domainOf(from.Address))
	msg.WriteString("Content-Transfer-Encoding: 8bit\r\n\r\n")
	msg.WriteString(strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\n", "\r\n") + "\r\n")
	return n.smtpSend(ctx, from.Address, addrs, msg.Bytes())
}

func mime(s string) string {
	for _, r := range s {
		if r > 127 {
			return "=?utf-8?q?" + qEncode(s) + "?="
		}
	}
	return s
}

func qEncode(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		switch {
		case c == ' ':
			b.WriteByte('_')
		case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '.', c == '-':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "=%02X", c)
		}
	}
	return b.String()
}

func domainOf(addr string) string {
	if _, d, ok := strings.Cut(addr, "@"); ok {
		return d
	}
	return "localhost"
}

func (n *Notifier) smtpSend(ctx context.Context, from string, to []string, msg []byte) error {
	port := n.SMTP.Port
	if port == 0 {
		port = 587
	}
	addr := net.JoinHostPort(n.SMTP.Host, strconv.Itoa(port))
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	var conn net.Conn
	var err error
	tlsConf := &tls.Config{ServerName: n.SMTP.Host, MinVersion: tls.VersionTLS12}
	if port == 465 {
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: tlsConf}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return err
	}
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	} else {
		conn.SetDeadline(time.Now().Add(time.Minute))
	}
	c, err := smtp.NewClient(conn, n.SMTP.Host)
	if err != nil {
		conn.Close()
		return err
	}
	defer c.Close()
	if port != 465 {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(tlsConf); err != nil {
				return err
			}
		}
	}
	if n.SMTP.Username != "" {
		// PlainAuth refuses to send the password over an unencrypted
		// connection (except to localhost).
		if err := c.Auth(smtp.PlainAuth("", n.SMTP.Username, n.SMTP.Password, n.SMTP.Host)); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	for _, r := range to {
		if err := c.Rcpt(r); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// Deploys raises alerts for failed production deploys (implementing
// deployer.Notifier). Previews aren't alerted on: their status shows on
// the pull request.
type Deploys struct {
	Alerts interface {
		Notify(ctx context.Context, ev Event) bool
	}
}

// DeploymentChanged is called on every status change.
func (d Deploys) DeploymentChanged(ctx context.Context, p store.Project, dep store.Deployment) {
	if dep.Environment != store.EnvProduction {
		return
	}
	ev := Event{
		Event: EventDeployFailed, Key: "deploy:" + p.ID, Link: "/projects/" + p.Name,
		Cooldown: time.Second, // every failure is news
	}
	switch dep.Status {
	case store.StatusFailed:
		ev.Level, ev.Title = store.LevelCritical, "Production deploy of "+p.Name+" failed"
		ev.Body = dep.Error
		if dep.GitSHA != "" {
			ev.Body = "Commit " + shortSHA(dep.GitSHA) + ": " + ev.Body
		}
		ev.Body += "\nIf an earlier deployment was live, it is still serving traffic."
	case store.StatusReady:
		ev.Level, ev.Title = store.LevelResolved, p.Name+" deployed successfully again"
	default:
		return
	}
	d.Alerts.Notify(ctx, ev)
}

func shortSHA(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}
