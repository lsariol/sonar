package agent

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/lsariol/sonar/internal/containers"
	"github.com/lsariol/sonar/internal/snapshot"
	"github.com/lsariol/sonar/internal/state"
)

// build assembles the snapshot from the latest readings. Callers hold a.mu.
func (a *Agent) build() snapshot.Snapshot {
	now := a.opts.Now().UTC()
	s := snapshot.Snapshot{
		Format:      snapshot.Format,
		GeneratedAt: now,
		Version:     a.opts.Version,
		Collectors:  make(map[string]snapshot.Collector, len(a.collectors)),
		Projects:    []snapshot.Project{},
		Checks:      []snapshot.Check{},
		Conditions:  []snapshot.Condition{},
		Attention:   []string{},
	}

	names := make([]string, 0, len(a.collectors))
	for name := range a.collectors {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		st := a.collectors[name].status(now)
		s.Collectors[name] = st
		switch st.State {
		case snapshot.Unavailable:
			s.Attention = append(s.Attention, name+": "+st.Error)
		case snapshot.Stale:
			s.Attention = append(s.Attention, fmt.Sprintf("%s: no reading since %s", name, st.LastOK.Format(time.RFC3339)))
		}
	}

	s.Host = a.buildHost()

	checksByProject := make(map[string][]state.State)
	for _, t := range a.targets {
		c := snapshot.Check{Project: t.project, Service: t.service, URL: t.url}
		if st := a.checks[t]; st != nil {
			c.State, c.ConsecutiveFailures = st.state, st.failures
			last := st.last
			at := last.At
			c.LastAt, c.LastOutcome, c.LastStatus, c.LastError = &at, string(last.Outcome), last.Status, last.Error
			if last.Latency > 0 {
				ms := last.Latency.Milliseconds()
				c.LastLatencyMs = &ms
			}
			if last.Refused {
				s.Attention = append(s.Attention, fmt.Sprintf("%s: %s: %s", whose(t.project, t.service), t.url, last.Error))
			}
		}
		s.Checks = append(s.Checks, c)
		checksByProject[t.project] = append(checksByProject[t.project], c.State)
	}
	s.Attention = append(s.Attention, a.refused...)
	s.Attention = append(s.Attention, a.uninspected...)

	dockerLastOK := a.collectors[dockerCollector].lastOK
	dockerFresh := !dockerLastOK.IsZero() && now.Sub(dockerLastOK) <= dockerFreshFor
	var refusedMetadata []string
	s.Projects, refusedMetadata = a.buildProjects(now, checksByProject, dockerFresh)
	s.Attention = append(s.Attention, refusedMetadata...)
	s.Databases = a.buildDatabases()
	s.Storage = a.storage
	s.Conditions = a.trackConditions(now, conditions(s))
	return s
}

func (a *Agent) buildHost() *snapshot.Host {
	if a.hostAt.IsZero() {
		return nil
	}
	h := &snapshot.Host{
		ReadAt:            a.hostAt.UTC(),
		CPUPercent:        a.cpuPct,
		CorePercents:      a.corePcts,
		MemoryTotal:       a.memory.Total,
		MemoryUsed:        a.memory.Used(),
		MemoryUsedPercent: a.memory.UsedPercent(),
		SwapTotal:         a.memory.SwapTotal,
		SwapUsed:          a.memory.SwapUsed(),
		Load1:             a.load.One,
		Load5:             a.load.Five,
		Load15:            a.load.Fifteen,
		UptimeSeconds:     a.uptime.Seconds(),
	}
	if c := a.collectors[netCollector]; c != nil && c.err == nil {
		for _, i := range a.netIfs {
			r := a.netRate[i.Name]
			h.Network = append(h.Network, snapshot.NetIf{Name: i.Name, RxRate: r[0], TxRate: r[1], RxBytes: i.RxBytes, TxBytes: i.TxBytes})
		}
	}
	if a.disk != nil {
		d := a.disk
		h.Disk = &snapshot.Disk{Total: d.Total, Used: d.Used, Available: d.Available, UsedPercent: d.UsedPercent(),
			Inodes: d.Inodes, InodesFree: d.InodesFree}
	}
	return h
}

// buildProjects groups containers by project and service, decides their states (stale Docker data is unknown),
// and reads each service's metadata labels, returning the values it refuses.
func (a *Agent) buildProjects(now time.Time, checksByProject map[string][]state.State, dockerFresh bool) ([]snapshot.Project, []string) {
	byProject := make(map[string]map[string][]containers.Container)
	for _, c := range a.containers {
		if byProject[c.Project] == nil {
			byProject[c.Project] = make(map[string][]containers.Container)
		}
		byProject[c.Project][c.Service] = append(byProject[c.Project][c.Service], c)
	}

	projects := make([]snapshot.Project, 0, len(byProject))
	var refused []string
	for name, services := range byProject {
		p := snapshot.Project{Project: name, Services: []snapshot.Service{}}
		for _, cs := range services {
			for _, c := range cs {
				p.Group = cmp.Or(p.Group, c.Group)
			}
		}
		var counted []state.State
		for svcName, cs := range services {
			k := serviceKey{name, svcName}
			svcState, ok := a.serviceState(k, cs, now)
			md := serviceMetadata(name, svcName, cs)
			refused = append(refused, md.problems...)
			svc := snapshot.Service{Service: svcName, State: svcState, Counted: ok, PublicURL: md.publicURL,
				HostAliases: md.aliases, Analytics: md.analytics, Containers: []snapshot.Container{}}
			if u := a.updates[k]; u != nil {
				svc.Update = &snapshot.ServiceUpdate{Since: u.started, From: u.from, To: u.to}
			}
			var usages []snapshot.Usage
			for _, c := range cs {
				u := a.usage[c.ID]
				usages = append(usages, u)
				svc.Containers = append(svc.Containers, snapshot.Container{
					ID: c.ID, Name: c.Name, Image: c.Image, Version: c.Version, State: c.State, Health: c.Health,
					ExitCode: c.ExitCode, RestartCount: c.RestartCount, CreatedAt: c.CreatedAt,
					StartedAt: c.StartedAt, FinishedAt: c.FinishedAt, CPULimit: c.CPULimit, MemoryLimit: c.MemoryLimit,
					Usage: u,
				})
			}
			svc.Usage = sumUsage(usages)
			if !dockerFresh {
				svc.State = state.Unknown
			}
			if ok {
				counted = append(counted, svc.State)
			}
			p.Services = append(p.Services, svc)
		}
		slices.SortFunc(p.Services, func(x, y snapshot.Service) int { return cmp.Compare(x.Service, y.Service) })

		p.State, p.Evidence = state.Project(counted, checksByProject[name])
		if !dockerFresh {
			p.State = state.Unknown
		}
		projects = append(projects, p)
	}
	slices.SortFunc(projects, func(x, y snapshot.Project) int { return cmp.Compare(x.Project, y.Project) })
	slices.Sort(refused)
	return projects, slices.Compact(refused)
}

// sumUsage adds up a service's containers; each figure is nil when no container has it.
func sumUsage(us []snapshot.Usage) snapshot.Usage {
	var total snapshot.Usage
	for _, u := range us {
		total.CPUCores = addFloat(total.CPUCores, u.CPUCores)
		total.NetRxRate = addFloat(total.NetRxRate, u.NetRxRate)
		total.NetTxRate = addFloat(total.NetTxRate, u.NetTxRate)
		total.BlkReadRate = addFloat(total.BlkReadRate, u.BlkReadRate)
		total.BlkWriteRate = addFloat(total.BlkWriteRate, u.BlkWriteRate)
		if u.MemoryBytes != nil {
			m := *u.MemoryBytes
			if total.MemoryBytes != nil {
				m += *total.MemoryBytes
			}
			total.MemoryBytes = &m
		}
	}
	return total
}

func addFloat(sum, v *float64) *float64 {
	if v == nil {
		return sum
	}
	n := *v
	if sum != nil {
		n += *sum
	}
	return &n
}

// noReadingYet is a collector's error before its first attempt ends.
const noReadingYet = "no reading yet"

// status is how a collector is doing at now.
func (c *collector) status(now time.Time) snapshot.Collector {
	st := snapshot.Collector{}
	if !c.lastOK.IsZero() {
		t := c.lastOK.UTC()
		st.LastOK = &t
	}
	switch {
	case c.err != nil && errors.Is(c.err, errors.ErrUnsupported):
		st.State, st.Error = snapshot.Unsupported, c.err.Error()
	case c.err != nil:
		st.State, st.Error = snapshot.Unavailable, c.err.Error()
	case c.lastOK.IsZero():
		st.State, st.Error = snapshot.Unavailable, noReadingYet
	case now.Sub(c.lastOK) > 3*c.every:
		st.State = snapshot.Stale
	default:
		st.State = snapshot.Available
	}
	return st
}
