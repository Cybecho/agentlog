package server

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Cache sizing and TTLs for read endpoints. Entries are additionally tagged
// with the service data generation, so any write (ingest, collector admin,
// settings, manual re-summarize) invalidates them immediately; the TTL only
// bounds staleness from changes the service cannot observe (the background
// summarizer writing block_summaries, wall-clock driven collector status).
const (
	responseCacheMax = 128
	cacheTTLRead     = 5 * time.Minute  // blocks / journal / metrics / activity-days
	cacheTTLSummary  = 60 * time.Second // block views while a summarizer is attached
	cacheTTLDash     = 10 * time.Second // dashboard: relative heartbeat status
)

type cacheEntry struct {
	gen     uint64
	expires time.Time
	val     any
}

// responseCache is a small, thread-safe, bounded TTL cache. Values must be
// treated as immutable by callers.
type responseCache struct {
	mu      sync.Mutex
	max     int
	now     func() time.Time
	entries map[string]cacheEntry
}

func newResponseCache(max int, now func() time.Time) *responseCache {
	if max <= 0 {
		max = responseCacheMax
	}
	if now == nil {
		now = time.Now
	}
	return &responseCache{max: max, now: now, entries: make(map[string]cacheEntry, max)}
}

// get returns the value for key if it was stored under generation gen and has
// not expired.
func (c *responseCache) get(key string, gen uint64) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	if e.gen != gen || !c.now().Before(e.expires) {
		delete(c.entries, key)
		return nil, false
	}
	return e.val, true
}

// put stores val for key, evicting expired/outdated entries first and then the
// entry closest to expiry when the cache is full.
func (c *responseCache) put(key string, gen uint64, ttl time.Duration, val any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if _, exists := c.entries[key]; !exists && len(c.entries) >= c.max {
		var victim string
		var victimExp time.Time
		for k, e := range c.entries {
			if e.gen != gen || !now.Before(e.expires) {
				delete(c.entries, k)
				continue
			}
			if victim == "" || e.expires.Before(victimExp) {
				victim, victimExp = k, e.expires
			}
		}
		if len(c.entries) >= c.max && victim != "" {
			delete(c.entries, victim)
		}
	}
	c.entries[key] = cacheEntry{gen: gen, expires: now.Add(ttl), val: val}
}

func (c *responseCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// cached returns the cached value for key or computes, stores and returns it.
// The generation is captured before computing, so a result racing with a
// concurrent write is stored under the old generation and never served.
func (sv *service) cached(key string, ttl time.Duration, compute func() (any, error)) (any, error) {
	if sv.cache == nil {
		return compute()
	}
	gen := sv.dataGen.Load()
	if v, ok := sv.cache.get(key, gen); ok {
		return v, nil
	}
	v, err := compute()
	if err != nil {
		return nil, err
	}
	sv.cache.put(key, gen, ttl, v)
	return v, nil
}

// bumpGen invalidates every cached response. Call after any data mutation.
func (sv *service) bumpGen() { sv.dataGen.Add(1) }

// blockViewTTL is the TTL for responses embedding LLM summaries, which the
// background summarizer may update without going through the service.
func (sv *service) blockViewTTL() time.Duration {
	if sv.sum != nil {
		return cacheTTLSummary
	}
	return cacheTTLRead
}

// jsonBody is an immutable encoded JSON response held in the cache. The
// gzip form is computed once on first use, so warm hits cost neither JSON
// encoding nor compression.
type jsonBody struct {
	raw  []byte
	once sync.Once
	gz   []byte
}

func newJSONBody(v any) (*jsonBody, error) {
	raw, err := marshalJSON(v)
	if err != nil {
		return nil, err
	}
	return &jsonBody{raw: raw}, nil
}

func (b *jsonBody) gzipped() []byte {
	b.once.Do(func() {
		var buf bytes.Buffer
		zw := gzipPool.Get().(*gzip.Writer)
		zw.Reset(&buf)
		_, err := zw.Write(b.raw)
		if cerr := zw.Close(); err == nil {
			err = cerr
		}
		zw.Reset(io.Discard)
		gzipPool.Put(zw)
		if err == nil {
			b.gz = buf.Bytes()
		}
	})
	return b.gz
}

// writeJSONBody writes a cached body, sending the precompressed form when
// the client accepts gzip (the gzip middleware then passes it through).
func writeJSONBody(w http.ResponseWriter, r *http.Request, status int, b *jsonBody) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	body := b.raw
	if len(b.raw) >= gzipMinSize && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		if gz := b.gzipped(); gz != nil {
			body = gz
			h.Set("Content-Encoding", "gzip")
		}
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}
