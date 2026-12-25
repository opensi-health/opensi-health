package main

import (
	"bufio"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// limit is the control group this process runs in, whose processor limit is
// set only when measuring begins: what comes before it, filling the database
// and the first round of checks, would take a day's worth of patience.
type limit struct {
	dir     string
	percent int
}

// set allows the group percent of one processor, as a container has it: so
// much in each tenth of a second, and then it stands still.
func (l limit) set() {
	if l.dir == "" {
		return
	}

	file, value := filepath.Join(l.dir, "cpu.max"), strconv.Itoa(l.percent*1000)+" 100000"
	if v1 := filepath.Join(l.dir, "cpu.cfs_quota_us"); exists(v1) {
		file, value = v1, strconv.Itoa(l.percent*1000)
	}

	if err := os.WriteFile(file, []byte(value), 0o644); err != nil {
		log.Fatalf("the processor limit: %v", err)
	}
}

// held is for how long the group had to stand still.
func (l limit) held() time.Duration {
	f, err := os.Open(filepath.Join(l.dir, "cpu.stat"))
	if l.dir == "" || err != nil {
		return 0
	}
	defer f.Close()

	for s := bufio.NewScanner(f); s.Scan(); {
		key, value, _ := strings.Cut(s.Text(), " ")
		n, _ := strconv.ParseInt(value, 10, 64)

		switch key {
		case "throttled_time": // version 1, in nanoseconds
			return time.Duration(n)
		case "throttled_usec":
			return time.Duration(n) * time.Microsecond
		}
	}

	return 0
}

func exists(file string) bool {
	_, err := os.Stat(file)

	return err == nil
}
