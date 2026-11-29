package metrics

import (
	"strconv"
	"sync"
)

// The cache lookup outcomes the registry counts. The label values are fixed,
// so the series count is bounded by these lists and never by a client.
var (
	cacheLayers  = [...]string{"exact", "semantic"}
	cacheResults = [...]string{"hit", "miss", "bypass"}
)

// similarityBuckets are the cosine scores a semantic hit can have: the cache
// refuses anything under 0.80, so the scale is the part that matters.
var similarityBuckets = [...]float64{0.80, 0.85, 0.90, 0.92, 0.94, 0.96, 0.98, 0.99}

// cacheCounts holds the lookups and the similarity histogram. It has its own
// lock so the request path never waits on the usage counters.
type cacheCounts struct {
	mu      sync.Mutex
	lookups map[[2]string]uint64
	sim     struct {
		counts [len(similarityBuckets) + 1]uint64
		sum    float64
		count  uint64
	}
}

func (c *cacheCounts) lookup(layer, result string) {
	if !known(cacheLayers[:], layer) || !known(cacheResults[:], result) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lookups == nil {
		c.lookups = map[[2]string]uint64{}
	}
	c.lookups[[2]string{layer, result}]++
}

func (c *cacheCounts) similarity(score float64) {
	if score < 0 || score > 1 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	i := 0
	for i < len(similarityBuckets) && score > similarityBuckets[i] {
		i++
	}
	c.sim.counts[i]++
	c.sim.sum += score
	c.sim.count++
}

func known(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// Lookup counts one cache decision. Nil-safe: a process with no registry counts
// nothing.
func (r *Registry) Lookup(layer, result string) {
	if r == nil {
		return
	}
	r.cache.lookup(layer, result)
}

// Similarity records the score of one semantic hit.
func (r *Registry) Similarity(score float64) {
	if r == nil {
		return
	}
	r.cache.similarity(score)
}

// writeCache writes the two cache families. Every layer and result is written,
// at zero when it has not happened, so a rate() over a fresh process has a
// series to read and an alert on "no hits" does not see a missing metric.
func (r *Registry) writeCache(out *writer) {
	c := &r.cache
	c.mu.Lock()
	lookups := make([]sample, 0, len(cacheLayers)*len(cacheResults))
	for _, layer := range cacheLayers {
		for _, result := range cacheResults {
			lookups = append(lookups, sample{
				labels: pair("layer", layer) + pair("result", result),
				value:  strconv.FormatUint(c.lookups[[2]string{layer, result}], 10),
			})
		}
	}
	counts, sum, n := c.sim.counts, c.sim.sum, c.sim.count
	c.mu.Unlock()

	out.family("rllmx_cache_lookups", "counter", "Response cache decisions by layer (exact, semantic) and result (hit, miss, bypass).", lookups)
	out.header("rllmx_cache_similarity", "histogram", "Cosine similarity of each semantic cache hit.")
	var cum uint64
	for i, b := range similarityBuckets {
		cum += counts[i]
		out.raw("rllmx_cache_similarity_bucket" + braces(pair("le", num(b))) + " " + strconv.FormatUint(cum, 10) + "\n")
	}
	cum += counts[len(similarityBuckets)]
	out.raw("rllmx_cache_similarity_bucket" + braces(pair("le", "+Inf")) + " " + strconv.FormatUint(cum, 10) + "\n")
	out.raw("rllmx_cache_similarity_sum " + num(sum) + "\n")
	out.raw("rllmx_cache_similarity_count " + strconv.FormatUint(n, 10) + "\n")
}
