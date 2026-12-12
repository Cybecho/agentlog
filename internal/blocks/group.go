package blocks

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

// anomalyBurstGap is how close identical anomalies must be to form one group.
// Antigravity's 20-minute polling errors fall inside this window.
const anomalyBurstGap = 45 * 60

// GroupAnomalies clusters repeated flags that share collector, agent, code,
// and project when successive blocks are at most anomalyBurstGap apart.
func GroupAnomalies(blocks []protocol.WorkBlock) []protocol.AnomalyGroup {
	type item struct {
		b protocol.WorkBlock
		a protocol.AnomalyFlag
	}
	var items []item
	for _, b := range blocks {
		for _, a := range b.Anomalies {
			if a.Code == "" {
				continue
			}
			items = append(items, item{b, a})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].b.StartTS != items[j].b.StartTS {
			return items[i].b.StartTS < items[j].b.StartTS
		}
		return items[i].b.BlockID < items[j].b.BlockID
	})
	type cluster struct {
		sig   string
		items []item
	}
	var clusters []cluster
	index := map[string]int{}
	for _, it := range items {
		sig := strings.Join([]string{it.b.CollectorID, it.b.Agent, it.a.Code, strings.ToLower(it.b.Project)}, "|")
		if n, ok := index[sig]; ok && it.b.StartTS-clusters[n].items[len(clusters[n].items)-1].b.StartTS <= anomalyBurstGap {
			clusters[n].items = append(clusters[n].items, it)
			continue
		}
		index[sig] = len(clusters)
		clusters = append(clusters, cluster{sig: sig, items: []item{it}})
	}
	out := make([]protocol.AnomalyGroup, 0, len(clusters))
	for _, c := range clusters {
		first, last := c.items[0], c.items[len(c.items)-1]
		ids := make([]string, 0, len(c.items))
		seen := map[string]bool{}
		state := ""
		for _, it := range c.items {
			if !seen[it.b.BlockID] {
				seen[it.b.BlockID] = true
				ids = append(ids, it.b.BlockID)
			}
			state = mergeTriage(state, it.a.State)
		}
		sum := sha256.Sum256([]byte(c.sig + "|" + first.b.BlockID))
		out = append(out, protocol.AnomalyGroup{
			Key:         hex.EncodeToString(sum[:8]),
			Code:        first.a.Code,
			Label:       first.a.Label,
			Agent:       first.b.Agent,
			Project:     first.b.Project,
			CollectorID: first.b.CollectorID,
			Details:     fmt.Sprintf("%s · %d회 · %s", first.a.Details, len(ids), spanLabel(first.b.StartTS, last.b.EndTS)),
			State:       state,
			Count:       len(ids),
			StartTS:     first.b.StartTS,
			EndTS:       last.b.EndTS,
			BlockIDs:    ids,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartTS != out[j].StartTS {
			return out[i].StartTS > out[j].StartTS
		}
		return out[i].Key < out[j].Key
	})
	return out
}

func mergeTriage(a, b string) string {
	if a == "" {
		if b == "" {
			return protocol.TriageOpen
		}
		return b
	}
	rank := func(s string) int {
		switch s {
		case protocol.TriageOpen, "":
			return 4
		case protocol.TriageAcknowledged:
			return 3
		case protocol.TriageMuted:
			return 2
		case protocol.TriageResolved:
			return 1
		default:
			return 4
		}
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}

func spanLabel(start, end int64) string {
	if end < start {
		end = start
	}
	mins := (end - start) / 60
	if mins < 1 {
		return "같은 시각"
	}
	if mins < 60 {
		return fmt.Sprintf("%d분 범위", mins)
	}
	return fmt.Sprintf("%d시간 %d분 범위", mins/60, mins%60)
}

// TriageKey is the map key used by the store for one block+code pair.
func TriageKey(blockID, code string) string {
	return blockID + "\t" + code
}
