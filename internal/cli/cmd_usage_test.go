package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/lsariol/sonar/internal/snapshot"
	"github.com/lsariol/sonar/internal/state"
	"github.com/lsariol/sonar/internal/store"
)

func TestDatabasesCommand(t *testing.T) {
	snap := testSnap(now)
	if _, _, err := run(t, testCLI(t, &snap, nil), "databases"); err == nil || !strings.Contains(err.Error(), "hasn't been read yet") {
		t.Errorf("before sparkdb is read: %v", err)
	}
	oldest := int64(90)
	snap.Databases = &snapshot.DatabaseServer{ReadAt: now, MaxConnections: 100, Connections: 7, Databases: []snapshot.Database{
		{Name: "AdminDB", SizeBytes: 8 << 20},
		{Name: "lys_db", Project: "lys", SizeBytes: 300 << 20, Connections: 5, Active: 1, OldestXactSecs: &oldest},
	}}
	o, e, err := run(t, testCLI(t, &snap, nil), "db")
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, "databases", o, "DATABASE", "lys_db", "lys", "300 MiB", "1 min", "AdminDB")
	if strings.Index(o, "lys_db") > strings.Index(o, "AdminDB") {
		t.Errorf("not largest first:\n%s", o)
	}
	mustContain(t, "databases", e, "2 databases; sparkdb has 7 of its 100 connections in use")
}

func TestDiskCommand(t *testing.T) {
	snap := testSnap(now)
	if _, _, err := run(t, testCLI(t, &snap, nil), "disk"); err == nil || !strings.Contains(err.Error(), "every 30 minutes") {
		t.Errorf("before a measurement: %v", err)
	}
	data, total := int64(5<<30), int64(5<<30)
	snap.Storage = &snapshot.DiskUse{MeasuredAt: now, Seconds: 12.4,
		Totals: snapshot.DiskTotals{Data: &total, Images: 2 << 30, BuildCache: 1 << 30},
		Projects: []snapshot.ProjectDisk{
			{Project: "plop", ImageBytes: 100 << 20},
			{Project: "sparkdb", DataBytes: &data, DataUnreadable: 3, ImageBytes: 400 << 20},
		}}
	o, e, err := run(t, testCLI(t, &snap, nil), "disk")
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, "disk", o, "DATA FOLDER", "sparkdb", "5.0 GiB (short)", "plop")
	if strings.Index(o, "sparkdb") > strings.Index(o, "plop") {
		t.Errorf("not largest first:\n%s", o)
	}
	mustContain(t, "disk", e, "2 projects", "build cache 1.0 GiB", "in 12 s", `"sparkdb" (3 entries)`)
}

func TestStatesCommand(t *testing.T) {
	snap := testSnap(now)
	db := goodDB()
	at := now.Truncate(time.Minute).Add(-3 * time.Hour)
	m := func(n int) time.Time { return at.Add(time.Duration(n) * time.Minute) }
	db.spans = []store.Span{
		{Project: "plop", State: state.Up, Start: m(0), End: m(60), Minutes: 60},
		{Project: "plop", State: state.Down, Start: m(60), End: m(65), Minutes: 5},
		{Project: "plop", State: state.Up, Start: m(65), End: m(100), Minutes: 35},
		{Project: "plop", State: state.Degraded, Start: m(100), End: m(102), Minutes: 2},
		{Project: "plop", State: state.Up, Start: m(102), End: m(180), Minutes: 78},
	}
	db.serviceTrouble = []store.ServiceTrouble{{Project: "plop", Service: "plop", Minute: m(61), State: state.Down}}
	slowMs := 2600
	db.checkTrouble = []store.CheckTrouble{{Project: "plop", Service: "plop", URL: "https://plop.mobasity.com", Minute: m(61),
		State: state.Down, Failures: 2, LastError: "HTTP 502 Bad Gateway"}, {Project: "plop", Service: "plop", URL: "https://plop.mobasity.com",
		Minute: m(100), State: state.Degraded, Slow: 2, LatencyMaxMs: &slowMs,
		Phases: &store.CheckPhases{DNSMs: 2, ConnectMs: 40, TLSMs: 90, WaitMs: 2410, ReadMs: 58}}}
	o, e, err := run(t, testCLI(t, &snap, db), "states plop")
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, "states", o, "LASTED", "down", "5 min", "plop down 1 min", "https://plop.mobasity.com down, 2 failed: HTTP 502 Bad Gateway",
		"https://plop.mobasity.com degraded, 2 slow, slowest 2.6 s (2.4 s waiting for the site)")
	mustContain(t, "states", e, `5 spans of "plop" over the last 7 days, 2 not operational`)

	if _, _, err := run(t, testCLI(t, &snap, db), "states nope"); err == nil || !strings.Contains(err.Error(), `No project "nope"`) {
		t.Errorf("an unknown project: %v", err)
	}
	if _, _, err := run(t, testCLI(t, &snap, db), "states plop --days 31"); err == nil || !strings.Contains(err.Error(), "from 1 to 30") {
		t.Errorf("--days 31: %v", err)
	}
}
