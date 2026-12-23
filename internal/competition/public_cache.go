package competition

import (
	"container/list"
	"sync"
	"time"
)

// publicCacheSize bounds the kept answers: a page or a result each. Past it
// the one read longest ago goes, so made-up filters cannot fill the memory.
const publicCacheSize = 256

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

func (c *publicCache) put(key string, value any, cleared uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cleared != c.cleared {
		return
	}
	if at, ok := c.entries[key]; ok {
		c.drop(at)
	}
	c.entries[key] = c.recent.PushFront(publicEntry{key: key, value: value, until: c.now().Add(c.ttl)})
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
	value, ok, cleared := c.get(key)
	if ok {
		return value.(T), nil
	}
	fresh, err := read()
	if err != nil {
		return fresh, err
	}
	c.put(key, fresh, cleared)
	return fresh, nil
}
