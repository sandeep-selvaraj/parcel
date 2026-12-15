package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/sandeep-selvaraj/parcel/internal/domains"
	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// previewKeyRE keeps preview hosts (<project>--<key>) valid DNS labels.
var previewKeyRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,28}[a-z0-9])?$`)

// ---- rollback ----

func (s *Server) rollback(w http.ResponseWriter, r *http.Request) {
	target, err := s.Store.GetDeployment(r.Context(), r.PathValue("id"))
	if err != nil {
		s.storeError(w, r, err, "deployment")
		return
	}
	dep, err := s.Deployer.Rollback(r.Context(), target.ID)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, dep)
}

// ---- previews ----

// Preview is one preview group with its newest deployment.
type Preview struct {
	Key        string           `json:"key"`
	URL        string           `json:"url"`
	PRNumber   int              `json:"pr_number,omitempty"`
	Live       bool             `json:"live"`
	Deployment store.Deployment `json:"latest"`
}

func (s *Server) listPreviews(w http.ResponseWriter, r *http.Request) {
	p, ok := s.project(w, r)
	if !ok {
		return
	}
	deps, err := s.Store.ListDeployments(r.Context(), p.ID, 500)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	byKey := map[string]*Preview{}
	var order []string
	for _, d := range deps { // newest first
		if d.PreviewKey == "" {
			continue
		}
		pv, seen := byKey[d.PreviewKey]
		if !seen {
			pv = &Preview{Key: d.PreviewKey, PRNumber: d.PRNumber, Deployment: d,
				URL: s.Deployer.URL(s.Deployer.Host(p.Name, d.PreviewKey))}
			byKey[d.PreviewKey] = pv
			order = append(order, d.PreviewKey)
		}
		if d.Status == store.StatusReady {
			pv.Live = true
			pv.URL = d.URL
		}
	}
	out := make([]Preview, 0, len(order))
	for _, k := range order {
		pv := byKey[k]
		// Closed previews (nothing live or in flight) aren't listed.
		if pv.Live || !store.Terminal(pv.Deployment.Status) {
			out = append(out, *pv)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) deletePreview(w http.ResponseWriter, r *http.Request) {
	p, ok := s.project(w, r)
	if !ok {
		return
	}
	n, err := s.Deployer.TeardownPreview(r.Context(), p.ID, r.PathValue("key"))
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if n == 0 {
		writeError(w, http.StatusNotFound, "no live or pending preview "+r.PathValue("key"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"torn_down": n})
}

// ---- custom domains ----

// DomainResponse is a domain plus what DNS to set up.
type DomainResponse struct {
	store.Domain
	// DNS lists records that would verify the domain.
	DNS []DNSRecord `json:"dns"`
	// DNSManaged means Parcel creates the record itself (tunnel mode).
	DNSManaged bool `json:"dns_managed,omitempty"`
}

// DNSRecord is a suggested DNS record.
type DNSRecord struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

func (s *Server) domainResponse(p store.Project, d store.Domain) DomainResponse {
	if s.Tunnel != nil {
		target := s.Tunnel.Status(context.Background()).TunnelID + ".cfargotunnel.com"
		return DomainResponse{Domain: d, DNSManaged: true,
			DNS: []DNSRecord{{Type: "CNAME", Name: d.Hostname, Value: target}}}
	}
	recs := []DNSRecord{{Type: "CNAME", Name: d.Hostname, Value: s.Deployer.Host(p.Name, "")}}
	for _, ip := range s.PublicIPs {
		t := "A"
		if strings.Contains(ip, ":") {
			t = "AAAA"
		}
		recs = append(recs, DNSRecord{Type: t, Name: d.Hostname, Value: ip})
	}
	return DomainResponse{Domain: d, DNS: recs}
}

func (s *Server) listDomains(w http.ResponseWriter, r *http.Request) {
	p, ok := s.project(w, r)
	if !ok {
		return
	}
	ds, err := s.Store.ListDomains(r.Context(), p.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i].Hostname < ds[j].Hostname })
	out := make([]DomainResponse, 0, len(ds))
	for _, d := range ds {
		out = append(out, s.domainResponse(p, d))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) addDomain(w http.ResponseWriter, r *http.Request) {
	p, ok := s.project(w, r)
	if !ok {
		return
	}
	var body struct {
		Hostname string `json:"hostname"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	host, err := domains.Validate(body.Hostname, s.Deployer.AppsDomain(), s.Deployer.APIHost())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	noteAudit(r, "hostname", host)
	d, err := s.Store.AddDomain(r.Context(), p.ID, host)
	if err != nil {
		s.storeError(w, r, err, "domain")
		return
	}
	// Check right away: DNS is often already set up.
	if s.Domains != nil {
		if ok, err := s.Domains.CheckOne(r.Context(), d); err == nil {
			if ok {
				if err := s.Deployer.Sync(r.Context()); err != nil {
					s.Log.Warn("sync routes after domain verified", "err", err)
				}
			}
			if fresh, err := s.Store.GetDomain(r.Context(), host); err == nil {
				d = fresh
			}
		}
	}
	writeJSON(w, http.StatusCreated, s.domainResponse(p, d))
}

func (s *Server) projectDomain(w http.ResponseWriter, r *http.Request) (store.Project, store.Domain, bool) {
	p, ok := s.project(w, r)
	if !ok {
		return p, store.Domain{}, false
	}
	host, err := store.NormalizeHostname(r.PathValue("hostname"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return p, store.Domain{}, false
	}
	d, err := s.Store.GetDomain(r.Context(), host)
	if err == nil && d.ProjectID != p.ID {
		err = store.ErrNotFound
	}
	if err != nil {
		s.storeError(w, r, err, "domain")
		return p, store.Domain{}, false
	}
	return p, d, true
}

func (s *Server) verifyDomain(w http.ResponseWriter, r *http.Request) {
	p, d, ok := s.projectDomain(w, r)
	if !ok {
		return
	}
	if s.Domains == nil {
		writeError(w, http.StatusServiceUnavailable, "domain verification is not running")
		return
	}
	verified, err := s.Domains.CheckOne(r.Context(), d)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if verified {
		if err := s.Deployer.Sync(r.Context()); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	d, err = s.Store.GetDomain(r.Context(), d.Hostname)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.domainResponse(p, d))
}

func (s *Server) deleteDomain(w http.ResponseWriter, r *http.Request) {
	p, d, ok := s.projectDomain(w, r)
	if !ok {
		return
	}
	if err := s.Store.DeleteDomain(r.Context(), p.ID, d.Hostname); err != nil {
		s.storeError(w, r, err, "domain")
		return
	}
	if d.Verified {
		if err := s.Deployer.Sync(r.Context()); err != nil && !errors.Is(err, store.ErrNotFound) {
			s.internalError(w, r, err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
