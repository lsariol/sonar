package cli

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lsariol/sonar/internal/api"
	"github.com/lsariol/sonar/internal/snapshot"
)

// maxStateDays is the longest `states` reaches back: the minutes are kept 30 days.
const maxStateDays = 30

// daysFlag reads --days from args: def when absent, an error naming form when not 1 to most.
func daysFlag(args []string, def, most int, form string) (int, []string, error) {
	value, rest, err := takeValue(args, "--days")
	if err != nil {
		return 0, nil, usageError{reason: err.Error() + ".", form: form}
	}
	if value == "" {
		return def, rest, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 || n > most {
		return 0, nil, usageError{reason: fmt.Sprintf("--days must be a number from 1 to %d.", most), form: form}
	}
	return n, rest, nil
}

func (c *CLI) databases(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return usageError{form: "databases"}
	}
	snap, err := c.snapshot()
	if err != nil {
		return err
	}
	d := snap.Databases
	if d == nil {
		return fmt.Errorf("sparkdb hasn't been read yet: \"status\" shows why.")
	}
	rows := [][]string{{"DATABASE", "PROJECT", "SIZE", "CONNECTIONS", "ACTIVE", "OLDEST TRANSACTION"}}
	list := slices.Clone(d.Databases)
	slices.SortFunc(list, func(a, b snapshot.Database) int { return cmp.Compare(b.SizeBytes, a.SizeBytes) })
	for _, db := range list {
		oldest := "-"
		if db.OldestXactSecs != nil {
			oldest = duration(time.Duration(*db.OldestXactSecs) * time.Second)
		}
		rows = append(rows, []string{db.Name, orDash(db.Project), size(uint64(max(db.SizeBytes, 0))),
			strconv.Itoa(db.Connections), strconv.Itoa(db.Active), oldest})
	}
	table(rows)
	info(fmt.Sprintf("%d %s; sparkdb has %d of its %d connections in use (read %s).", len(list),
		plural(len(list), "database", "databases"), d.Connections, d.MaxConnections, formatTime(d.ReadAt)))
	return nil
}

func (c *CLI) disk(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return usageError{form: "disk"}
	}
	snap, err := c.snapshot()
	if err != nil {
		return err
	}
	u := snap.Storage
	if u == nil {
		return fmt.Errorf("Disk use hasn't been measured yet: sonar-proxy measures a minute after it starts, then every 30 minutes.")
	}
	total := func(p snapshot.ProjectDisk) int64 {
		t := p.ImageBytes + p.ContainerBytes + p.VolumeBytes
		if p.DataBytes != nil {
			t += *p.DataBytes
		}
		return t
	}
	list := slices.Clone(u.Projects)
	slices.SortFunc(list, func(a, b snapshot.ProjectDisk) int { return cmp.Compare(total(b), total(a)) })
	rows := [][]string{{"PROJECT", "DATA FOLDER", "IMAGES", "CONTAINERS", "VOLUMES", "TOTAL"}}
	var short []string
	for _, p := range list {
		data := "-"
		if p.DataBytes != nil {
			data = size(uint64(*p.DataBytes))
		}
		if p.DataUnreadable > 0 {
			data += " (short)"
			short = append(short, fmt.Sprintf("%q (%d entries)", p.Project, p.DataUnreadable))
		}
		rows = append(rows, []string{p.Project, data, size(uint64(p.ImageBytes)), size(uint64(p.ContainerBytes)),
			size(uint64(p.VolumeBytes)), size(uint64(total(p)))})
	}
	table(rows)
	data := "-"
	if u.Totals.Data != nil {
		data = size(uint64(*u.Totals.Data))
	}
	info(fmt.Sprintf("%d %s. In all: data folders %s, images %s, containers %s, volumes %s, build cache %s. Measured %s in %s.",
		len(list), plural(len(list), "project", "projects"), data, size(uint64(u.Totals.Images)), size(uint64(u.Totals.Containers)),
		size(uint64(u.Totals.Volumes)), size(uint64(u.Totals.BuildCache)), formatTime(u.MeasuredAt),
		duration(time.Duration(u.Seconds*float64(time.Second)).Round(time.Second))))
	if len(short) > 0 {
		warn("Some entries couldn't be read, so these folders are larger than shown: " + strings.Join(short, ", ") + ". \"status\" says why.")
	}
	return nil
}

func (c *CLI) states(ctx context.Context, args []string) error {
	form := "states <project> [--days N]"
	n, rest, err := daysFlag(args[1:], 7, maxStateDays, form)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return usageError{form: form}
	}
	project := rest[0]
	db, err := c.database(ctx)
	if err != nil {
		return err
	}
	now := c.opts.Now().UTC()
	length := time.Duration(n) * 24 * time.Hour
	to := now.Truncate(time.Minute).Add(time.Minute)
	from := to.Add(-length)
	spans, err := db.StateSpans(ctx, from, to)
	if err != nil {
		return err
	}
	services, err := db.ServiceTroubles(ctx, from, to)
	if err != nil {
		return err
	}
	checks, err := db.CheckTroubles(ctx, from, to)
	if err != nil {
		return err
	}
	list := api.ProjectSpans(now, length, project, spans, services, checks)
	if len(list) == 0 {
		if !slices.Contains(c.projectNames(), project) {
			return fmt.Errorf("No project %q is running, and it has no history in the last %d days. \"projects\" lists what's running.", project, n)
		}
		info(fmt.Sprintf("No history of %q in the last %d %s.", project, n, plural(n, "day", "days")))
		return nil
	}
	rows := [][]string{{"FROM", "TO", "STATE", "LASTED", "NOT UP"}}
	bad := 0
	for _, sp := range list {
		var why []string
		for _, s := range sp.Services {
			why = append(why, fmt.Sprintf("%s %s %d min", s.Service, s.State, s.Minutes))
		}
		for _, ch := range sp.Checks {
			w := fmt.Sprintf("%s %s", ch.URL, ch.State)
			if ch.Failures > 0 {
				w += fmt.Sprintf(", %d failed", ch.Failures)
			}
			if ch.Slow > 0 {
				w += fmt.Sprintf(", %d slow", ch.Slow)
			}
			if s := ch.Slowest; s != nil {
				phase, ms := s.Mostly()
				w += fmt.Sprintf(", slowest %s (%s %s)", seconds(s.Ms), seconds(ms), phase)
			}
			if ch.LastError != nil {
				w += ": " + *ch.LastError
			}
			why = append(why, w)
		}
		if sp.State != "operational" && sp.State != "unknown" {
			bad++
		}
		rows = append(rows, []string{formatTime(sp.Start), formatTime(sp.End), sp.State, duration(sp.End.Sub(sp.Start)),
			orDash(strings.Join(why, "; "))})
	}
	table(rows)
	info(fmt.Sprintf("%d %s of %q over the last %d %s, %d not operational; gaps over 5 minutes are unknown.",
		len(list), plural(len(list), "span", "spans"), project, n, plural(n, "day", "days"), bad))
	return nil
}
