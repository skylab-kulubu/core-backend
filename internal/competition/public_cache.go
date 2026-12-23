package competition

import (
	"container/list"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// publicCacheSize bounds the kept answers: a page or a result each. Past it
// the one read longest ago goes, so made-up filters cannot fill the memory.
const publicCacheSize = 256

// tableCacheSize bounds the kept tables, which are larger: a row per Entrant
// and a mark per question. A Competition nobody may see is kept too, as that
// alone; a slug nobody has is not.
const tableCacheSize = 64

// publicCache keeps answers in this process's memory for ttl. core runs as
// one process; a second one would only answer as late as ttl.
type publicCache struct {
	ttl time.Duration
	max int
	now func() time.Time

	mu      sync.Mutex
	entries map[string]*list.Element
	// recent holds the entries, the last read first.
	recent *list.List
	// cleared counts clear: an answer whose reading began before the last
	// one is not kept, for it may show what was just taken down.
	cleared uint64

	// reading are the answers being read now, by cleared and key: whoever
	// asks meanwhile waits for the same reading.
	reading singleflight.Group
}

type publicEntry struct {
	key   string
	value any
	until time.Time
}

func newPublicCache(ttl time.Duration, max int) *publicCache {
	return &publicCache{ttl: ttl, max: max, now: time.Now, entries: map[string]*list.Element{}, recent: list.New()}
}

// get is the kept value of key, and what put needs to keep a new one.
func (c *publicCache) get(key string) (value any, ok bool, cleared uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at, ok := c.entries[key]
	if !ok {
		return nil, false, c.cleared
	}
	entry := at.Value.(publicEntry)
	if !c.now().Before(entry.until) {
		c.drop(at)
		return nil, false, c.cleared
	}
	c.recent.MoveToFront(at)
	return entry.value, true, c.cleared
}

func (c *publicCache) put(key string, value any, ttl time.Duration, cleared uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cleared != c.cleared {
		return
	}
	if at, ok := c.entries[key]; ok {
		c.drop(at)
	}
	c.entries[key] = c.recent.PushFront(publicEntry{key: key, value: value, until: c.now().Add(ttl)})
	if c.recent.Len() > c.max {
		c.drop(c.recent.Back())
	}
}

func (c *publicCache) drop(at *list.Element) {
	delete(c.entries, c.recent.Remove(at).(publicEntry).key)
}

func (c *publicCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cleared++
	clear(c.entries)
	c.recent.Init()
}

// cached is key's kept answer, or what read gives now; an error is not kept.
// The answer is shared: nobody changes it.
func cached[T any](c *publicCache, key string, read func() (T, error)) (T, error) {
	return cachedFor(c, key, read, func(T) time.Duration { return c.ttl })
}

// cachedFor is cached for an answer that says how long it is kept. One reading
// of a key runs at a time; a request that comes after clear does not share one
// that began before it.
func cachedFor[T any](c *publicCache, key string, read func() (T, error), ttl func(T) time.Duration) (T, error) {
	value, ok, cleared := c.get(key)
	if ok {
		return value.(T), nil
	}
	got, err, _ := c.reading.Do(strconv.FormatUint(cleared, 10)+" "+key, func() (any, error) {
		// Another reading may have ended since the look above.
		if value, ok, _ := c.get(key); ok {
			return value, nil
		}
		fresh, err := read()
		if err == nil {
			c.put(key, fresh, ttl(fresh), cleared)
		}
		return fresh, err
	})
	return got.(T), err
}
