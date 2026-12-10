package metrics

import (
	"slices"
	"strconv"
	"sync"
)

// The admission refusals the registry counts. The label values are fixed, so
// the series count is bounded by these lists and never by a client, a key or an
// address.
var (
	admissionScopes  = [...]string{"ip", "key"}
	admissionReasons = [...]string{"rpm", "tpm", "concurrency", "queue_full", "queue_timeout"}
)

// waitBuckets are the queue waits in seconds a request can have; the line's own
// timeout is at most five minutes.
var waitBuckets = [...]float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 300}

// admissionCounts holds the refusals and the wait histogram. It has its own
// lock so the request path never waits on the usage counters.
type admissionCounts struct {
	mu       sync.Mutex
	rejected map[[2]string]uint64
	wait     struct {
		counts [len(waitBuckets) + 1]uint64
		sum    float64
		count  uint64
	}
}

// Admission counts one refused request. The scope is "ip" or "key"; the reason
// is one of rpm, tpm, concurrency, queue_full and queue_timeout. Nil-safe: a
// process with no registry counts nothing.
func (r *Registry) Admission(scope, reason string) {
	if r == nil || !slices.Contains(admissionScopes[:], scope) || !slices.Contains(admissionReasons[:], reason) {
		return
	}
	a := &r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.rejected == nil {
		a.rejected = map[[2]string]uint64{}
	}
	a.rejected[[2]string{scope, reason}]++
}

// AdmissionWait records how long an admitted request stood in line, in seconds.
func (r *Registry) AdmissionWait(seconds float64) {
	if r == nil || seconds < 0 {
		return
	}
	a := &r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	i := 0
	for i < len(waitBuckets) && seconds > waitBuckets[i] {
		i++
	}
	a.wait.counts[i]++
	a.wait.sum += seconds
	a.wait.count++
}

// writeAdmission writes the family with every scope and reason, at zero until
// it happens, so a rate() over a fresh process has a series to read. queued is
// read from the gate at scrape time.
func (r *Registry) writeAdmission(out *writer, queued int64) {
	a := &r.admission
	a.mu.Lock()
	rejected := make([]sample, 0, len(admissionScopes)*len(admissionReasons))
	for _, scope := range admissionScopes {
		for _, reason := range admissionReasons {
			rejected = append(rejected, sample{
				labels: pair("scope", scope) + pair("reason", reason),
				value:  strconv.FormatUint(a.rejected[[2]string{scope, reason}], 10),
			})
		}
	}
	counts, sum, n := a.wait.counts, a.wait.sum, a.wait.count
	a.mu.Unlock()

	out.family("rllmx_admission_rejections", "counter", "Requests refused admission by scope (ip, key) and reason.", rejected)
	out.header("rllmx_admission_queue_wait_seconds", "histogram", "Seconds an admitted request waited in a key's line.")
	var cum uint64
	for i, b := range waitBuckets {
		cum += counts[i]
		out.raw("rllmx_admission_queue_wait_seconds_bucket" + braces(pair("le", num(b))) + " " + strconv.FormatUint(cum, 10) + "\n")
	}
	cum += counts[len(waitBuckets)]
	out.raw("rllmx_admission_queue_wait_seconds_bucket" + braces(pair("le", "+Inf")) + " " + strconv.FormatUint(cum, 10) + "\n")
	out.raw("rllmx_admission_queue_wait_seconds_sum " + num(sum) + "\n")
	out.raw("rllmx_admission_queue_wait_seconds_count " + strconv.FormatUint(n, 10) + "\n")
	out.family("rllmx_admission_queued", "gauge", "Requests waiting in a key's line right now.", []sample{{value: strconv.FormatInt(queued, 10)}})
}
