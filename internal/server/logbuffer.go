package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Cybecho/agentlog/pkg/protocol"
)

type LogBuffer struct {
	mu         sync.RWMutex
	entries    []protocol.LogEntry
	next, size int
	seq        int64
}

func NewLogBuffer(capacity int) *LogBuffer {
	if capacity <= 0 {
		capacity = 1000
	}
	return &LogBuffer{entries: make([]protocol.LogEntry, capacity)}
}
func (b *LogBuffer) add(e protocol.LogEntry) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	e.Seq = b.seq
	b.entries[b.next] = e
	b.next = (b.next + 1) % len(b.entries)
	if b.size < len(b.entries) {
		b.size++
	}
}
func (b *LogBuffer) Query(level, event, q string, limit int) protocol.LogsResponse {
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	level = strings.ToUpper(strings.TrimSpace(level))
	event = strings.ToLower(strings.TrimSpace(event))
	q = strings.ToLower(strings.TrimSpace(q))
	out := protocol.LogsResponse{Counts: map[string]int{"INFO": 0, "WARN": 0, "ERROR": 0, "DEBUG": 0}, Entries: []protocol.LogEntry{}}
	if b == nil {
		return out
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	out.TotalBuffered = b.size
	for i := 0; i < b.size; i++ {
		e := b.entries[(b.next-1-i+len(b.entries))%len(b.entries)]
		out.Counts[e.Level]++
		if level != "" && e.Level != level {
			continue
		}
		if event != "" && !strings.Contains(strings.ToLower(e.Msg), event) {
			continue
		}
		raw, _ := json.Marshal(e.Attrs)
		if q != "" && !strings.Contains(strings.ToLower(e.Msg), q) && !strings.Contains(strings.ToLower(string(raw)), q) {
			continue
		}
		if len(out.Entries) < limit { // Copy the attributes so callers cannot mutate the buffer.
			if e.Attrs != nil {
				data, _ := json.Marshal(e.Attrs)
				var attrs map[string]any
				_ = json.Unmarshal(data, &attrs)
				e.Attrs = attrs
			}
			out.Entries = append(out.Entries, e)
		}
	}
	return out
}

type teeHandler struct {
	primary slog.Handler
	buf     *LogBuffer
	attrs   []groupedAttr
	groups  []string
}
type groupedAttr struct {
	groups []string
	attr   slog.Attr
}

func NewTeeHandler(primary slog.Handler, buf *LogBuffer) slog.Handler {
	return &teeHandler{primary: primary, buf: buf}
}
func (h *teeHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.primary.Enabled(ctx, l)
}
func (h *teeHandler) Handle(ctx context.Context, r slog.Record) error {
	err := h.primary.Handle(ctx, r)
	if h.buf == nil {
		return err
	}
	attrs := map[string]any{}
	var put func(map[string]any, []string, slog.Attr)
	put = func(dst map[string]any, groups []string, a slog.Attr) {
		a.Value = a.Value.Resolve()
		if a.Equal(slog.Attr{}) {
			return
		}
		for _, g := range groups {
			if g == "" {
				continue
			}
			sub, ok := dst[g].(map[string]any)
			if !ok {
				sub = map[string]any{}
				dst[g] = sub
			}
			dst = sub
		}
		if a.Value.Kind() == slog.KindGroup {
			if a.Key != "" {
				sub, ok := dst[a.Key].(map[string]any)
				if !ok {
					sub = map[string]any{}
					dst[a.Key] = sub
				}
				dst = sub
			}
			for _, child := range a.Value.Group() {
				put(dst, nil, child)
			}
			return
		}
		if a.Key != "" {
			dst[a.Key] = a.Value.Any()
		}
	}
	for _, a := range h.attrs {
		put(attrs, a.groups, a.attr)
	}
	r.Attrs(func(a slog.Attr) bool { put(attrs, h.groups, a); return true }) // Freeze arbitrary mutable attribute values at write time.
	data, e := json.Marshal(attrs)
	var frozen map[string]any
	if e == nil {
		_ = json.Unmarshal(data, &frozen)
	} else {
		frozen = map[string]any{"encoding_error": e.Error()}
	}
	h.buf.add(protocol.LogEntry{Time: r.Time.UTC().Format(time.RFC3339Nano), Level: r.Level.String(), Msg: r.Message, Attrs: frozen})
	return err
}
func (h *teeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	n := *h
	n.primary = h.primary.WithAttrs(attrs)
	n.attrs = append([]groupedAttr(nil), h.attrs...)
	for _, a := range attrs {
		n.attrs = append(n.attrs, groupedAttr{append([]string(nil), h.groups...), a})
	}
	return &n
}
func (h *teeHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	n := *h
	n.primary = h.primary.WithGroup(name)
	n.groups = append(append([]string(nil), h.groups...), name)
	return &n
}
