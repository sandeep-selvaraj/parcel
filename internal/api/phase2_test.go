package api

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/sandeep-selvaraj/parcel/internal/store"
)

func TestProjectGitAndStaticSettings(t *testing.T) {
	e := newEnv(t)
	e.json("POST", "/api/v1/projects", map[string]any{"name": "web"}, 201, nil)

	var p store.Project
	e.json("PATCH", "/api/v1/projects/web", map[string]any{
		"repo": "https://github.com/Acme/site.git", "prod_branch": "release",
		"build_type": "static", "build_command": "npm run export", "output_dir": "out",
	}, 200, &p)
	if p.RepoURL != "Acme/site" || p.ProdBranch != "release" || p.BuildCommand != "npm run export" || p.OutputDir != "out" {
		t.Fatalf("project = %+v", p)
	}
	got, _ := e.st.ProjectsForRepo(context.Background(), "acme/SITE")
	if len(got) != 1 {
		t.Fatalf("ProjectsForRepo = %v", got)
	}
	for _, bad := range []map[string]any{
		{"repo": "not a repo"}, {"output_dir": "../etc"}, {"prod_branch": "a..b"},
	} {
		e.json("PATCH", "/api/v1/projects/web", bad, 400, nil)
	}
}

func TestPreviewUploadAndTeardown(t *testing.T) {
	e := newEnv(t)
	e.json("POST", "/api/v1/projects", map[string]any{"name": "web"}, 201, nil)
	resp := e.do("POST", "/api/v1/projects/web/deployments?preview=feature-x", "application/gzip",
		bytes.NewReader(gzipBytes("src")))
	var dep store.Deployment
	json.NewDecoder(resp.Body).Decode(&dep)
	if resp.StatusCode != 202 || dep.Environment != store.EnvPreview || dep.PreviewKey != "feature-x" {
		t.Fatalf("code %d dep %+v", resp.StatusCode, dep)
	}
	if r := e.do("POST", "/api/v1/projects/web/deployments?preview=Bad--Key", "application/gzip",
		bytes.NewReader(gzipBytes("src"))); r.StatusCode != 400 {
		t.Fatalf("bad preview key: code %d", r.StatusCode)
	}

	var previews []Preview
	e.json("GET", "/api/v1/projects/web/previews", nil, 200, &previews)
	if len(previews) != 1 || previews[0].Key != "feature-x" || previews[0].URL != "https://web--feature-x.apps.test" {
		t.Fatalf("previews = %+v", previews)
	}
	e.json("DELETE", "/api/v1/projects/web/previews/feature-x", nil, 200, nil)
	e.json("DELETE", "/api/v1/projects/web/previews/missing", nil, 404, nil)
}

func TestRollbackEndpoint(t *testing.T) {
	e := newEnv(t)
	e.json("POST", "/api/v1/projects", map[string]any{"name": "web"}, 201, nil)
	p, _ := e.st.GetProject(context.Background(), "web")
	d, _ := e.st.CreateDeployment(context.Background(), store.Deployment{ProjectID: p.ID})
	var out store.Deployment
	e.json("POST", "/api/v1/deployments/"+d.ID+"/rollback", nil, 202, &out)
	if out.RollbackOf != d.ID || len(e.enq.rollbacks) != 1 {
		t.Fatalf("rollback = %+v, calls %v", out, e.enq.rollbacks)
	}
	e.json("POST", "/api/v1/deployments/dep_nope/rollback", nil, 404, nil)
}

func TestDomainsEndpoints(t *testing.T) {
	e := newEnv(t)
	e.json("POST", "/api/v1/projects", map[string]any{"name": "web"}, 201, nil)
	e.json("POST", "/api/v1/projects", map[string]any{"name": "other"}, 201, nil)

	var d DomainResponse
	e.json("POST", "/api/v1/projects/web/domains", map[string]string{"hostname": "WWW.Example.com."}, 201, &d)
	if d.Hostname != "www.example.com" || d.Verified || d.LastError == "" {
		t.Fatalf("domain = %+v", d)
	}
	if len(d.DNS) != 2 || d.DNS[0].Value != "web.apps.test" || d.DNS[1].Type != "A" {
		t.Fatalf("dns = %+v", d.DNS)
	}
	syncs := e.enq.syncs
	e.json("POST", "/api/v1/projects/web/domains", map[string]string{"hostname": "ok.example.com"}, 201, &d)
	if !d.Verified || e.enq.syncs != syncs+1 {
		t.Fatalf("expected immediate verification and sync: %+v", d)
	}

	e.json("POST", "/api/v1/projects/web/domains", map[string]string{"hostname": "x.apps.test"}, 400, nil)
	e.json("POST", "/api/v1/projects/web/domains", map[string]string{"hostname": "parcel.test"}, 400, nil)
	e.json("POST", "/api/v1/projects/other/domains", map[string]string{"hostname": "ok.example.com"}, 409, nil)

	// Another project can't see or remove it.
	e.json("POST", "/api/v1/projects/other/domains/ok.example.com/verify", nil, 404, nil)
	e.json("DELETE", "/api/v1/projects/other/domains/ok.example.com", nil, 404, nil)

	var list []DomainResponse
	e.json("GET", "/api/v1/projects/web/domains", nil, 200, &list)
	if len(list) != 2 || list[0].Hostname != "ok.example.com" {
		t.Fatalf("list = %+v", list)
	}
	e.json("POST", "/api/v1/projects/web/domains/www.example.com/verify", nil, 200, &d)
	if d.Verified {
		t.Fatal("www should still be unverified")
	}
	e.json("DELETE", "/api/v1/projects/web/domains/ok.example.com", nil, 204, nil)
	e.json("GET", "/api/v1/projects/web/domains", nil, 200, &list)
	if len(list) != 1 {
		t.Fatalf("after delete: %+v", list)
	}
}
