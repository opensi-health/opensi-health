package vitals

import (
	"os"
	"path/filepath"
	"runtime/metrics"
	"strconv"
	"strings"
)

// groups is where a container sees its own control group.
const groups = "/sys/fs/cgroup"

// container reads this process's container. Without a limit the group may be
// the whole machine's, with whatever else runs there: the figure is then the
// process's own.
func container() reading {
	r := readGroups(groups)

	if !r.cpuKnown || r.cores == 0 {
		r.used, r.cpuKnown = processTime()
	}

	if r.mem == 0 || r.room == 0 {
		r.mem = processMemory()
	}

	return r
}

// readGroups reads a control group: version 2, and version 1 where that is
// what the machine has. A file that is missing or says something else leaves
// its figure unknown.
func readGroups(root string) reading {
	var r reading

	if used, ok := field(root, "cpu.stat", "usage_usec"); ok {
		r.used, r.cpuKnown = used/1e6, true

		// "15000 100000": the time allowed in each period, or "max".
		if f := strings.Fields(text(root, "cpu.max")); len(f) == 2 {
			r.cores = share(f[0], f[1])
		}
	} else if used, ok := number(text(root, "cpuacct/cpuacct.usage")); ok {
		r.used, r.cpuKnown = used/1e9, true
		r.cores = share(text(root, "cpu/cpu.cfs_quota_us"), text(root, "cpu/cpu.cfs_period_us"))
	}

	mem, limit, idle := "memory.current", "memory.max", "inactive_file"
	if text(root, mem) == "" {
		mem, limit, idle = "memory/memory.usage_in_bytes", "memory/memory.limit_in_bytes", "total_inactive_file"
	}

	if used, ok := number(text(root, mem)); ok {
		// Pages of files nobody is reading are given back when they are
		// wanted: they are not in use.
		if spare, ok := field(root, filepath.Join(filepath.Dir(mem), "memory.stat"), idle); ok && spare < used {
			used -= spare
		}

		r.mem = uint64(used)
	}

	// Version 1 writes "no limit" as a number near 2^63.
	if room, ok := number(text(root, limit)); ok && room > 0 && room < 1<<60 {
		r.room = uint64(room)
	}

	return r
}

func text(root, name string) string {
	b, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		return ""
	}

	return strings.TrimSpace(string(b))
}

func number(s string) (float64, bool) {
	v, err := strconv.ParseFloat(s, 64)

	return v, err == nil && v >= 0
}

// share is a quota of a period, in cores; 0 where there is no quota.
func share(quota, period string) float64 {
	q, ok := number(quota)
	p, also := number(period)

	if !ok || !also || q == 0 || p == 0 {
		return 0
	}

	return q / p
}

// field is one value of a file of "name value" lines.
func field(root, name, key string) (float64, bool) {
	for _, line := range strings.Split(text(root, name), "\n") {
		if k, v, ok := strings.Cut(line, " "); ok && k == key {
			return number(strings.TrimSpace(v))
		}
	}

	return 0, false
}

// processMemory is what the Go runtime holds of the machine's memory.
func processMemory() uint64 {
	m := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	metrics.Read(m)

	for _, x := range m {
		if x.Value.Kind() != metrics.KindUint64 {
			return 0
		}
	}

	return m[0].Value.Uint64() - m[1].Value.Uint64()
}
