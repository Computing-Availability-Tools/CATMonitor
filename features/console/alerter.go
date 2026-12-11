package main

import (
	"sort"
	"time"

	"github.com/Computing-Availability-Tools/CATMonitor/features/snapshot"
)

// Alerter turns node state transitions into console events. Both dimensions
// (connectivity, health) are edge-triggered: a persistent state never
// re-fires, mirroring faultsub's 变迁驱动 philosophy. The initial observation
// of a critical node does fire — the console restart trade-off is documented
// and accepted (restarts are rare; JSONL keeps the audit trail).
type Alerter struct {
	threshold int
	emit      func(Event)
}

// NewAlerter builds an alerter that emits events below the given health
// score threshold (Grade Critical boundary, default 60).
func NewAlerter(threshold int, emit func(Event)) *Alerter {
	return &Alerter{threshold: threshold, emit: emit}
}

// OnConnectivity reports a connectivity transition. Persistent states
// (from == to) never fire. Initial discovery (unknown → online) emits
// nothing; offline transitions (from online or unknown) and recoveries
// (offline → online) each emit one event.
func (a *Alerter) OnConnectivity(v NodeView, from, to NodeStatus, now time.Time) {
	if from == to {
		return
	}
	var typ string
	switch {
	case from == StatusOffline && to == StatusOnline:
		typ = eventNodeBackOnline
	case to == StatusOffline:
		typ = eventNodeOffline
	default:
		return
	}
	a.emit(Event{
		Time:   now,
		Node:   v.Name,
		Labels: v.Labels,
		Type:   typ,
		From:   string(from),
		To:     string(to),
		Score:  latestScore(v),
	})
}

// OnSample evaluates the health dimension for an online node's fresh
// snapshot and returns the new down state for the caller to persist. Only a
// change versus prevDown fires an event; node_critical carries the top
// deductions as detail.
func (a *Alerter) OnSample(v NodeView, prevDown bool, snap *snapshot.GlobalSnapshot, now time.Time) bool {
	down := snap.Health.Score < a.threshold
	if down == prevDown {
		return down
	}
	ev := Event{
		Time:   now,
		Node:   v.Name,
		Labels: v.Labels,
		Score:  snap.Health.Score,
	}
	if down {
		ev.Type = eventNodeCritical
		ev.From, ev.To = "ok", "critical"
		ev.Detail = topDeductions(snap, 3)
	} else {
		ev.Type = eventNodeRecovered
		ev.From, ev.To = "critical", "ok"
	}
	a.emit(ev)
	return down
}

// latestScore returns the node's last known health score (0 when none).
func latestScore(v NodeView) int {
	if v.Latest == nil {
		return 0
	}
	return v.Latest.Health.Score
}

// topDeductions flattens a snapshot's per-component deductions and returns
// the n heaviest ones (component + rule + penalty) for event detail.
func topDeductions(snap *snapshot.GlobalSnapshot, n int) []DeductionInfo {
	var all []DeductionInfo
	for comp, cs := range snap.Health.Components {
		for _, d := range cs.Deductions {
			all = append(all, DeductionInfo{Component: comp, Rule: d.Rule, Penalty: d.Penalty})
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Penalty != all[j].Penalty {
			return all[i].Penalty > all[j].Penalty
		}
		return all[i].Component < all[j].Component
	})
	if len(all) > n {
		all = all[:n]
	}
	return all
}
