package store

import (
	"context"
	"errors"
	"testing"
)

func TestServicesLinksAndBackups(t *testing.T) {
	s, box, ctx := openTest(t), testBox(t), context.Background()

	sv, err := s.CreateService(ctx, box, Service{Name: "main-db", Kind: KindPostgres, Version: "17-alpine",
		BackupIntervalHours: 24}, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if sv.Status != ServiceCreating || sv.BackupKeep != 7 {
		t.Fatalf("sv = %+v", sv)
	}
	if _, err := s.CreateService(ctx, box, Service{Name: "main-db", Kind: KindRedis, Version: "7"}, "x"); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate name: %v", err)
	}
	for _, bad := range []Service{
		{Name: "Bad", Kind: KindRedis, Version: "7"},
		{Name: "ok", Kind: "mongo", Version: "7"},
		{Name: "ok", Kind: KindRedis, Version: "7; rm -rf"},
	} {
		if _, err := s.CreateService(ctx, box, bad, "x"); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	got, err := s.GetServiceSecret(ctx, box, "main-db")
	if err != nil || got.Password != "s3cret" || got.ID != sv.ID {
		t.Fatalf("secret = %+v %v", got, err)
	}
	if err := s.SetServiceState(ctx, sv.ID, ServiceRunning, "cid", ""); err != nil {
		t.Fatal(err)
	}
	sv.BackupIntervalHours, sv.BackupKeep = 0, 3
	if err := s.UpdateServiceSettings(ctx, sv); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetService(ctx, sv.ID); got.Status != ServiceRunning || got.ContainerID != "cid" || got.BackupKeep != 3 {
		t.Fatalf("after updates: %+v", got)
	}

	p, _ := s.CreateProject(ctx, Project{Name: "web"})
	if err := s.LinkService(ctx, sv.ID, p.ID, "", LinkAll); err != nil {
		t.Fatal(err)
	}
	if err := s.LinkService(ctx, sv.ID, p.ID, "MAIN_", LinkProduction); err != nil {
		t.Fatal(err)
	}
	if err := s.LinkService(ctx, sv.ID, p.ID, "lower_", LinkAll); err == nil {
		t.Fatal("bad prefix accepted")
	}
	links, _ := s.ListLinks(ctx, "", p.ID)
	if len(links) != 1 || links[0].EnvPrefix != "MAIN_" || links[0].Scope != LinkProduction || links[0].ServiceName != "main-db" {
		t.Fatalf("links = %+v", links)
	}

	b, _ := s.CreateBackup(ctx, sv.ID, TriggerManual)
	b.Status, b.File, b.SizeBytes = BackupDone, "/x/bak.dump", 42
	if err := s.FinishBackup(ctx, b); err != nil {
		t.Fatal(err)
	}
	b2, _ := s.CreateBackup(ctx, sv.ID, TriggerScheduled)
	if err := s.FailRunningBackups(ctx); err != nil {
		t.Fatal(err)
	}
	list, _ := s.ListBackups(ctx, sv.ID)
	if len(list) != 2 || list[0].ID != b2.ID || list[0].Status != BackupFailed || !list[1].Local || list[1].SizeBytes != 42 {
		t.Fatalf("backups = %+v", list)
	}

	if err := s.DeleteService(ctx, sv.ID); err != nil {
		t.Fatal(err)
	}
	if links, _ := s.ListLinks(ctx, "", ""); len(links) != 0 {
		t.Fatal("links not cascaded")
	}
	if list, _ := s.ListBackups(ctx, sv.ID); len(list) != 0 {
		t.Fatal("backups not cascaded")
	}
}
