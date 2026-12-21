package agent

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/lsariol/sonar/internal/checks"
	"github.com/lsariol/sonar/internal/containers"
)

// The analytics label's values; an analytics service decides what they mean.
const (
	analyticsAudience    = "audience"
	analyticsOperational = "operational-only"
)

// maxAliases is how many hostnames one host-aliases label may list.
const maxAliases = 20

// metadata is what a service's labels say about it: where it answers, and how traffic to it counts.
type metadata struct {
	publicURL string   // the public-url label, normalized; "" when unset or refused
	aliases   []string // more hostnames, sorted, without the public URL's own
	analytics string   // audience or operational-only; "" when the label is invalid
	problems  []string // refused label values, for attention
}

// serviceMetadata reads a service's labels from its newest running container, the configuration deployed last.
func serviceMetadata(project, service string, cs []containers.Container) metadata {
	if len(cs) == 0 {
		return metadata{analytics: analyticsAudience}
	}
	c := slices.MaxFunc(cs, func(x, y containers.Container) int {
		return cmp.Or(cmp.Compare(isRunning(x), isRunning(y)), x.CreatedAt.Compare(y.CreatedAt), cmp.Compare(x.ID, y.ID))
	})
	var md metadata
	refuse := func(label, why string) {
		md.problems = append(md.problems, fmt.Sprintf("%s: label %s %s", whose(project, service), label, why))
	}

	ownHost := ""
	if c.PublicURL != "" {
		if u, err := checks.Validate(c.PublicURL); err == nil {
			u.Host = strings.ToLower(u.Host)
			md.publicURL = u.String()
			ownHost = strings.TrimSuffix(u.Hostname(), ".")
		} // a refused public-url label is already in attention, from the checks
	}

	md.aliases = []string{}
	listed := 0
	for raw := range strings.FieldsFuncSeq(c.HostAliases, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		if listed++; listed > maxAliases {
			continue // counted only, so a huge label costs no more than its length
		}
		host, err := checks.Hostname(raw)
		switch {
		case err != nil:
			refuse(containers.AliasesLabel, fmt.Sprintf("refuses %s: %s", quoted(raw), err))
		case host != ownHost && !slices.Contains(md.aliases, host):
			md.aliases = append(md.aliases, host)
		}
	}
	if listed > maxAliases {
		refuse(containers.AliasesLabel, fmt.Sprintf("lists %d hostnames: only the first %d are read", listed, maxAliases))
	}
	slices.Sort(md.aliases)

	switch v := strings.ToLower(strings.TrimSpace(c.Analytics)); v {
	case "":
		md.analytics = analyticsAudience
	case analyticsAudience, analyticsOperational:
		md.analytics = v
	default:
		refuse(containers.AnalyticsLabel, fmt.Sprintf("is %s: it must be audience or operational-only", quoted(c.Analytics)))
	}
	return md
}

// isRunning is 1 for a running container, so it sorts above stopped ones.
func isRunning(c containers.Container) int {
	if c.State == "running" {
		return 1
	}
	return 0
}

// maxQuoted is how much of a refused label value attention shows.
const maxQuoted = 80

// quoted is a label value for attention, cut short so one label can't flood it.
func quoted(s string) string {
	if len(s) > maxQuoted {
		s = strings.ToValidUTF8(s[:maxQuoted], "") + "…"
	}
	return strconv.Quote(s)
}
