package agent

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lsariol/sonar/internal/containers"
)

// TestServiceMetadata: aliases are checked, normalized, deduplicated and sorted; analytics defaults to audience.
func TestServiceMetadata(t *testing.T) {
	c := running('a', "plop", "plop", " https://Plop.Mobasity.com/ ")
	c.HostAliases = "WWW.plop.mobasity.com, plop.mobasity.com old.plop.mobasity.com,www.plop.mobasity.com"
	md := serviceMetadata("plop", "plop", []containers.Container{c})
	if md.publicURL != "https://plop.mobasity.com/" || !slices.Equal(md.aliases, []string{"old.plop.mobasity.com", "www.plop.mobasity.com"}) ||
		md.analytics != analyticsAudience || len(md.problems) != 0 {
		t.Errorf("metadata = %+v; want the public URL's host left out of the aliases and audience by default", md)
	}

	c = running('b', "vista", "vista", "https://vista.mobasity.com")
	c.Analytics = " Operational-Only "
	if md := serviceMetadata("vista", "vista", []containers.Container{c}); md.analytics != analyticsOperational || len(md.aliases) != 0 || md.aliases == nil {
		t.Errorf("metadata = %+v; want operational-only and no aliases", md)
	}

	c = running('c', "dibs", "dibs", "")
	c.HostAliases, c.Analytics = "dibs.mobasity.com,https://x.mobasity.com,cove", "private"
	md = serviceMetadata("dibs", "dibs", []containers.Container{c})
	if md.publicURL != "" || !slices.Equal(md.aliases, []string{"dibs.mobasity.com"}) || md.analytics != "" || len(md.problems) != 3 {
		t.Fatalf("metadata = %+v; want the one good alias, no analytics and three problems", md)
	}
	for _, want := range []string{`dibs/dibs: label com.mobasity.host-aliases="dibs.mobasity.com,https://x.mobasity.com,cove" is refused: "https://x.mobasity.com"`,
		`"cove" must be a public hostname`, `dibs/dibs: label com.mobasity.analytics="private" must be audience or operational-only`} {
		if !strings.Contains(strings.Join(md.problems, "\n"), want) {
			t.Errorf("problems = %q; want %q", md.problems, want)
		}
	}

	var many []string
	for i := range maxAliases + 5 {
		many = append(many, strings.Repeat("a", i+1)+".mobasity.com")
	}
	c = running('d', "lys", "lys", "")
	c.HostAliases = strings.Join(many, ",")
	if md := serviceMetadata("lys", "lys", []containers.Container{c}); len(md.aliases) != maxAliases || len(md.problems) != 1 {
		t.Errorf("%d aliases, problems %q; want %d and one problem", len(md.aliases), md.problems, maxAliases)
	}
}

// TestMetadataDuringDeploy: the newest running container's labels win, so a deploy that changes them shows at once.
func TestMetadataDuringDeploy(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	old := running('a', "plop", "plop", "https://plop.mobasity.com")
	old.CreatedAt, old.HostAliases = now.Add(-time.Hour), "www.plop.mobasity.com"
	fresh := running('b', "plop", "plop", "https://plop.mobasity.com")
	fresh.CreatedAt, fresh.HostAliases = now.Add(-time.Minute), "plop.example.com"
	stopped := running('c', "plop", "plop", "https://plop.mobasity.com")
	stopped.CreatedAt, stopped.State, stopped.HostAliases = now, "exited", "stale.mobasity.com"

	md := serviceMetadata("plop", "plop", []containers.Container{old, stopped, fresh})
	if !slices.Equal(md.aliases, []string{"plop.example.com"}) {
		t.Errorf("aliases = %q; want the newest running container's", md.aliases)
	}
	if md := serviceMetadata("plop", "plop", []containers.Container{stopped}); !slices.Equal(md.aliases, []string{"stale.mobasity.com"}) {
		t.Errorf("aliases = %q; with nothing running, the newest container's", md.aliases)
	}
}

// TestMetadataInSnapshot: each service carries its metadata, and refused values are in attention.
func TestMetadataInSnapshot(t *testing.T) {
	web := running('a', "plop", "plop", "https://plop.mobasity.com")
	web.HostAliases = "www.plop.mobasity.com"
	worker := running('b', "plop", "worker", "")
	worker.Analytics = "operational"
	a, _ := newTestAgent(t, &fakeDocker{list: []containers.Container{web, worker}}, &fakeChecker{})
	a.sampleDocker(context.Background())
	s := a.build()

	if len(s.Projects) != 1 || len(s.Projects[0].Services) != 2 {
		t.Fatalf("projects = %+v", s.Projects)
	}
	plop, w := s.Projects[0].Services[0], s.Projects[0].Services[1]
	if plop.PublicURL != "https://plop.mobasity.com" || !slices.Equal(plop.HostAliases, []string{"www.plop.mobasity.com"}) || plop.Analytics != analyticsAudience {
		t.Errorf("plop = %+v", plop)
	}
	if w.PublicURL != "" || len(w.HostAliases) != 0 || w.Analytics != "" {
		t.Errorf("worker = %+v; want no URL, no aliases, and no analytics for an invalid label", w)
	}
	if !slices.Contains(s.Attention, `plop/worker: label com.mobasity.analytics="operational" must be audience or operational-only`) {
		t.Errorf("attention = %q", s.Attention)
	}
}
