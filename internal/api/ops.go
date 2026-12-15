package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sandeep-selvaraj/parcel/internal/alerts"
	"github.com/sandeep-selvaraj/parcel/internal/runtime"
	"github.com/sandeep-selvaraj/parcel/internal/store"
	"github.com/sandeep-selvaraj/parcel/internal/tunnel"
	"github.com/sandeep-selvaraj/parcel/internal/update"
	"github.com/sandeep-selvaraj/parcel/internal/upkeep"
	"github.com/sandeep-selvaraj/parcel/internal/version"
)

// TunnelStatus reports the Cloudflare Tunnel's state.
type TunnelStatus interface {
	Status(ctx context.Context) tunnel.Status
}

// Ops are the operations features: metrics, alerts and upkeep.
type Ops struct {
	Alerts      *alerts.Notifier
	SMTPEnabled bool
	Janitor     *upkeep.Janitor
	Updates     *update.Checker
	// HostInfo describes the machine (Docker's view); optional.
	HostInfo func(ctx context.Context) (runtime.HostInfo, error)
	// SampleInterval is how often metrics are taken, for clients.
	SampleInterval time.Duration
}

// ---- metrics ----

var ranges = map[string]time.Duration{
	"1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour,
}

// MetricsResponse is one series.
type MetricsResponse struct {
	Scope  string               `json:"scope"`
	Ref    string               `json:"ref,omitempty"`
	Name   string               `json:"name,omitempty"`
	Range  string               `json:"range"`
	Bucket int64                `json:"bucket_seconds"`
	Points []store.MetricSample `json:"points"`
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rng := q.Get("range")
	if rng == "" {
		rng = "1h"
	}
	span, ok := ranges[rng]
	if !ok {
		writeError(w, http.StatusBadRequest, "range must be 1h, 6h, 24h or 7d")
		return
	}
	resp := MetricsResponse{Scope: q.Get("scope"), Range: rng}
	switch resp.Scope {
	case "", store.ScopeHost:
		resp.Scope = store.ScopeHost
	case store.ScopeProject:
		p, err := s.Store.GetProject(r.Context(), q.Get("ref"))
		if err != nil {
			s.storeError(w, r, err, "project")
			return
		}
		resp.Ref, resp.Name = p.ID, p.Name
	case store.ScopeService:
		sv, err := s.Store.GetService(r.Context(), q.Get("ref"))
		if err != nil {
			s.storeError(w, r, err, "database")
			return
		}
		resp.Ref, resp.Name = sv.ID, sv.Name
	default:
		writeError(w, http.StatusBadRequest, "scope must be host, project or service")
		return
	}
	// About 120 points per chart, never finer than the sample interval.
	resp.Bucket = int64(span.Seconds()) / 120
	if min := int64(s.Ops.SampleInterval.Seconds()); resp.Bucket < min {
		resp.Bucket = min
	}
	now := time.Now().Unix()
	pts, err := s.Store.QueryMetrics(r.Context(), resp.Scope, resp.Ref, now-int64(span.Seconds()), now+1, resp.Bucket)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	resp.Points = nonNil(pts)
	writeJSON(w, http.StatusOK, resp)
}

// SummaryItem is the latest sample of a project or database.
type SummaryItem struct {
	Name   string             `json:"name"`
	Kind   string             `json:"kind,omitempty"`
	Sample store.MetricSample `json:"sample"`
}

// MetricsSummary is everything's latest sample.
type MetricsSummary struct {
	Host     *store.MetricSample `json:"host"`
	Projects []SummaryItem       `json:"projects"`
	Services []SummaryItem       `json:"services"`
}

func (s *Server) metricsSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// Only samples from the last few intervals count as current.
	since := time.Now().Add(-3*s.Ops.SampleInterval - time.Minute).Unix()
	latest, err := s.Store.LatestMetrics(ctx, since)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := MetricsSummary{Projects: []SummaryItem{}, Services: []SummaryItem{}}
	projects, _ := s.Store.ListProjects(ctx)
	pname := map[string]string{}
	for _, p := range projects {
		pname[p.ID] = p.Name
	}
	svcs, _ := s.Store.ListServices(ctx)
	sname := map[string]store.Service{}
	for _, sv := range svcs {
		sname[sv.ID] = sv
	}
	for i := range latest {
		m := latest[i]
		switch m.Scope {
		case store.ScopeHost:
			out.Host = &m
		case store.ScopeProject:
			if n, ok := pname[m.Ref]; ok {
				out.Projects = append(out.Projects, SummaryItem{Name: n, Sample: m})
			}
		case store.ScopeService:
			if sv, ok := sname[m.Ref]; ok {
				out.Services = append(out.Services, SummaryItem{Name: sv.Name, Kind: sv.Kind, Sample: m})
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- alerts ----

func (s *Server) listAlerts(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	list, err := s.Store.ListAlerts(r.Context(), limit, before)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, nonNil(list))
}

// ChannelResponse is a channel with its secret masked.
type ChannelResponse struct {
	store.AlertChannel
	Target string `json:"target"`
}

func channelResponse(ch store.AlertChannel) ChannelResponse {
	return ChannelResponse{AlertChannel: ch, Target: alerts.MaskTarget(ch.Kind, ch.Target)}
}

func (s *Server) listChannels(w http.ResponseWriter, r *http.Request) {
	chs, err := s.Store.ListAlertChannels(r.Context(), s.Box)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]ChannelResponse, len(chs))
	for i, ch := range chs {
		out[i] = channelResponse(ch)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) createChannel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name   string `json:"name"`
		Kind   string `json:"kind"`
		Target string `json:"target"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Target = strings.TrimSpace(req.Target)
	if req.Name == "" {
		req.Name = req.Kind
	}
	noteAudit(r, "name", req.Name)
	noteAudit(r, "kind", req.Kind)
	if err := alerts.ValidateTarget(req.Kind, req.Target, s.Ops.SMTPEnabled); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ch, err := s.Store.CreateAlertChannel(r.Context(), s.Box, store.AlertChannel{Name: req.Name, Kind: req.Kind, Target: req.Target})
	switch {
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil && strings.HasPrefix(err.Error(), "invalid"):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, channelResponse(ch))
}

func (s *Server) deleteChannel(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.DeleteAlertChannel(r.Context(), r.PathValue("channel")); err != nil {
		s.storeError(w, r, err, "alert channel")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) testChannel(w http.ResponseWriter, r *http.Request) {
	ch, err := s.Store.GetAlertChannel(r.Context(), s.Box, r.PathValue("channel"))
	if err != nil {
		s.storeError(w, r, err, "alert channel")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	err = s.Ops.Alerts.Send(ctx, ch, alerts.Event{
		Event: alerts.EventTest, Key: "test", Level: store.LevelInfo,
		Title: "Test alert from Parcel",
		Body:  "Sent by " + currentUser(r).Email + ". If you can read this, alerts reach this channel.",
		Link:  "/server",
	})
	if err != nil {
		writeError(w, http.StatusBadGateway, "delivery failed: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"delivered": true})
}

// ---- system ----

// SystemResponse describes the server.
type SystemResponse struct {
	Version   string              `json:"version"`
	Commit    string              `json:"commit"`
	Update    *update.Status      `json:"update,omitempty"`
	Host      *runtime.HostInfo   `json:"host,omitempty"`
	Usage     *store.MetricSample `json:"usage,omitempty"`
	Tunnel    *tunnel.Status      `json:"tunnel,omitempty"`
	Upkeep    *upkeep.Report      `json:"upkeep,omitempty"`
	Pruning   bool                `json:"pruning"`
	Email     bool                `json:"email_alerts"`
	Interval  int                 `json:"sample_seconds"`
	Retention map[string]string   `json:"retention"`
}

func (s *Server) system(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	resp := SystemResponse{
		Version: version.Version, Commit: version.Commit, Email: s.Ops.SMTPEnabled,
		Interval: int(s.Ops.SampleInterval.Seconds()),
		Retention: map[string]string{
			"metrics": "7 days", "alerts": "90 days", "audit": "365 days",
		},
	}
	if s.Ops.Updates != nil {
		st := s.Ops.Updates.Status()
		resp.Update = &st
	}
	if s.Ops.HostInfo != nil {
		hctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if h, err := s.Ops.HostInfo(hctx); err == nil {
			resp.Host = &h
		}
		cancel()
	}
	if latest, err := s.Store.LatestMetrics(ctx, time.Now().Add(-10*time.Minute).Unix()); err == nil {
		for i := range latest {
			if latest[i].Scope == store.ScopeHost {
				resp.Usage = &latest[i]
			}
		}
	}
	if s.Tunnel != nil {
		st := s.Tunnel.Status(ctx)
		resp.Tunnel = &st
	}
	if s.Ops.Janitor != nil {
		resp.Upkeep = s.Ops.Janitor.Last()
		resp.Pruning = s.Ops.Janitor.Running()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) prune(w http.ResponseWriter, r *http.Request) {
	if s.Ops.Janitor == nil {
		writeError(w, http.StatusServiceUnavailable, "upkeep isn't running")
		return
	}
	// Pruning the build cache can take minutes; finish even if the
	// client goes away.
	rep := s.Ops.Janitor.Run(context.WithoutCancel(r.Context()), time.Now())
	writeJSON(w, http.StatusOK, rep)
}
