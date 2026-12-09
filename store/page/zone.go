package page

// The page shows its times in the stack's time zone (STACK_TZ), which the
// engine gives with the dashboard groups, with the zone named: "29 Nov 2026,
// 11:27 PM EST". When it can't be told (the engine doesn't answer, or names
// no zone this binary knows), the times are UTC, labelled "UTC". The zone is
// kept for zoneTTL (a failure for zoneRetry), so the pages ask the engine for
// it at most every few minutes.

import (
	"context"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // the page's sandbox needn't have the system's tz database
)

const (
	zoneTTL   = 10 * time.Minute
	zoneRetry = time.Minute
)

// zone is the time zone the page shows a request's times in.
type zone struct{ loc *time.Location }

func (z zone) in(t time.Time) time.Time {
	if z.loc == nil {
		return t.UTC()
	}
	return t.In(z.loc)
}

// Date is a time as the page shows it: "29 Nov 2026, 11:27 PM EST".
func (z zone) Date(t time.Time) string { return z.in(t).Format("2 Jan 2006, 3:04 PM MST") }

// Day is a date alone: "29 Nov 2026" (an image's build date).
func (z zone) Day(t time.Time) string { return z.in(t).Format("2 Jan 2006") }

// DayISO is Day for a <time datetime>: "2026-11-29".
func (z zone) DayISO(t time.Time) string { return z.in(t).Format("2006-01-02") }

// Clock is a time of day: "11:27 PM EST".
func (z zone) Clock(t time.Time) string { return z.in(t).Format("3:04 PM MST") }

// Name is the zone's name: "America/Indiana/Indianapolis", or "UTC".
func (z zone) Name() string {
	if z.loc == nil {
		return "UTC"
	}
	return z.loc.String()
}

// zoneCache keeps the zone the engine last named.
type zoneCache struct {
	mu   sync.Mutex
	loc  *time.Location
	at   time.Time
	good bool // the last read named a zone this binary knows
	have bool
}

// zone is the stack's time zone, from the engine's groups answer (kept).
func (p *Page) zone(ctx context.Context) zone {
	c := &p.zones
	c.mu.Lock()
	if c.have {
		ttl := zoneRetry
		if c.good {
			ttl = zoneTTL
		}
		if age := p.now().Sub(c.at); age >= 0 && age < ttl {
			loc := c.loc
			c.mu.Unlock()
			return zone{loc}
		}
	}
	c.mu.Unlock()
	g, err := p.Engine.Groups(ctx)
	if err != nil {
		p.logEngine(err)
		p.noteZone("", false)
		return zone{}
	}
	return zone{p.noteZone(g.TimeZone, true)}
}

// noteZone keeps the zone a groups answer named (answered: the engine
// answered; name "" is no zone), and returns it (nil: UTC).
func (p *Page) noteZone(name string, answered bool) *time.Location {
	var loc *time.Location
	if answered && name != "" && name != "Local" && !strings.ContainsAny(name, " \n") {
		if l, err := time.LoadLocation(name); err == nil {
			loc = l
		}
	}
	c := &p.zones
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loc, c.at, c.good, c.have = loc, p.now(), loc != nil, true
	return loc
}

// logClock is a log line's time of day, as the page shows it: "11:27:05 PM".
func (z zone) logClock(t time.Time) string { return z.in(t).Format("3:04:05 PM") }

// zoneLine says, under a log, what zone its times are in: "EST
// (America/Indiana/Indianapolis)", or "UTC".
func (z zone) zoneLine(t time.Time) string {
	abbr := z.in(t).Format("MST")
	if z.Name() == abbr {
		return abbr
	}
	return abbr + " (" + z.Name() + ")"
}
