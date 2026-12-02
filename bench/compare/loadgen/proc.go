package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// clockTicks is the unit of the CPU times in /proc/<pid>/stat. It is 100
// on all common Linux builds.
const clockTicks = 100

// ProcLoad is the memory and CPU use of a process tree during a run.
type ProcLoad struct {
	Processes        int     `json:"processes"`
	PeakRSSMiB       float64 `json:"peak_rss_mib"`
	PeakPSSMiB       float64 `json:"peak_pss_mib"`
	CPUSeconds       float64 `json:"cpu_seconds"`
	CPUCores         float64 `json:"cpu_cores"`
	CPUMicrosPerReq  float64 `json:"cpu_us_per_request"`
	MeasuredSeconds  float64 `json:"measured_seconds"`
	SampleIntervalMS int     `json:"sample_interval_ms"`
}

// IdleMem is one line of "loadgen mem".
type IdleMem struct {
	Kind      string    `json:"kind"`
	Target    string    `json:"target"`
	Processes int       `json:"processes"`
	RSSMiB    float64   `json:"rss_mib"`
	PSSMiB    float64   `json:"pss_mib"`
	Time      time.Time `json:"time"`
}

// snapshot is the sum over the processes of a tree at one time.
type snapshot struct {
	procs    int
	rssKiB   uint64
	pssKiB   uint64
	cpuTicks uint64
}

func procFS() fs.FS { return os.DirFS("/proc") }

// treePIDs returns root and all its descendants.
func treePIDs(fsys fs.FS, root int) ([]int, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("read /proc: %w", err)
	}
	children := map[int][]int{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || !e.IsDir() {
			continue
		}
		b, err := fs.ReadFile(fsys, e.Name()+"/stat")
		if err != nil {
			continue // The process stopped.
		}
		ppid, _, err := parseStat(b)
		if err != nil {
			continue
		}
		children[ppid] = append(children[ppid], pid)
	}
	if _, err := fs.Stat(fsys, strconv.Itoa(root)); err != nil {
		return nil, fmt.Errorf("process %d: %w", root, err)
	}
	pids := []int{root}
	for i := 0; i < len(pids); i++ {
		pids = append(pids, children[pids[i]]...)
	}
	return pids, nil
}

// parseStat returns the parent PID and the user plus system CPU time of a
// /proc/<pid>/stat file.
func parseStat(b []byte) (ppid int, ticks uint64, err error) {
	// The command name in parentheses can contain spaces, so the fields
	// start after the last ')'.
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, 0, errors.New("stat has no command name")
	}
	f := strings.Fields(string(b[i+1:]))
	// f[0] is field 3 (state). ppid is field 4, utime is 14, stime is 15.
	if len(f) < 13 {
		return 0, 0, errors.New("stat has too few fields")
	}
	ppid, err = strconv.Atoi(f[1])
	if err != nil {
		return 0, 0, fmt.Errorf("stat ppid: %w", err)
	}
	ut, err1 := strconv.ParseUint(f[11], 10, 64)
	st, err2 := strconv.ParseUint(f[12], 10, 64)
	if err := errors.Join(err1, err2); err != nil {
		return 0, 0, fmt.Errorf("stat cpu time: %w", err)
	}
	return ppid, ut + st, nil
}

// fieldKiB returns the value of a "Name:   1234 kB" line, or 0.
func fieldKiB(b []byte, name string) uint64 {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := sc.Text()
		rest, ok := strings.CutPrefix(line, name+":")
		if !ok {
			continue
		}
		v, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimSpace(rest), " kB"), 10, 64)
		if err != nil {
			return 0
		}
		return v
	}
	return 0
}

// takeSnapshot sums the RSS, PSS and CPU time of the tree of root.
func takeSnapshot(fsys fs.FS, root int) (snapshot, error) {
	pids, err := treePIDs(fsys, root)
	if err != nil {
		return snapshot{}, err
	}
	var s snapshot
	for _, pid := range pids {
		dir := strconv.Itoa(pid)
		stat, err := fs.ReadFile(fsys, dir+"/stat")
		if err != nil {
			continue
		}
		_, ticks, err := parseStat(stat)
		if err != nil {
			continue
		}
		status, err := fs.ReadFile(fsys, dir+"/status")
		if err != nil {
			continue
		}
		s.procs++
		s.cpuTicks += ticks
		s.rssKiB += fieldKiB(status, "VmRSS")
		if rollup, err := fs.ReadFile(fsys, dir+"/smaps_rollup"); err == nil {
			s.pssKiB += fieldKiB(rollup, "Pss")
		}
	}
	return s, nil
}

// procSampler takes a snapshot of a process tree at a fixed interval. It
// keeps the peak memory after the measurement start, and the CPU time
// between the measurement start and stop.
type procSampler struct {
	fsys     fs.FS
	root     int
	interval time.Duration
	cancel   context.CancelFunc
	done     chan struct{}

	mu        sync.Mutex
	started   bool
	cpuStart  uint64
	tStart    time.Time
	peak      snapshot
	lastError error
}

func startSampler(ctx context.Context, fsys fs.FS, root int, interval time.Duration, mStart time.Time) (*procSampler, error) {
	if _, err := takeSnapshot(fsys, root); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	p := &procSampler{fsys: fsys, root: root, interval: interval, cancel: cancel, done: make(chan struct{})}
	go p.loop(ctx, mStart)
	return p, nil
}

func (p *procSampler) loop(ctx context.Context, mStart time.Time) {
	defer close(p.done)
	t := time.NewTicker(p.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if now.Before(mStart) {
				continue
			}
			s, err := takeSnapshot(p.fsys, p.root)
			p.mu.Lock()
			if err != nil {
				p.lastError = err
			} else {
				if !p.started {
					p.started, p.cpuStart, p.tStart = true, s.cpuTicks, now
				}
				p.peak.procs = max(p.peak.procs, s.procs)
				p.peak.rssKiB = max(p.peak.rssKiB, s.rssKiB)
				p.peak.pssKiB = max(p.peak.pssKiB, s.pssKiB)
			}
			p.mu.Unlock()
		}
	}
}

// stop ends the sampling and returns the result. requests is the number of
// requests in the measurement window.
func (p *procSampler) stop(requests int) *ProcLoad {
	end, err := takeSnapshot(p.fsys, p.root)
	tEnd := time.Now()
	p.cancel()
	<-p.done
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil || !p.started {
		return nil
	}
	secs := tEnd.Sub(p.tStart).Seconds()
	cpu := float64(end.cpuTicks-p.cpuStart) / clockTicks
	load := &ProcLoad{
		Processes:        p.peak.procs,
		PeakRSSMiB:       float64(p.peak.rssKiB) / 1024,
		PeakPSSMiB:       float64(p.peak.pssKiB) / 1024,
		CPUSeconds:       cpu,
		MeasuredSeconds:  secs,
		SampleIntervalMS: int(p.interval / time.Millisecond),
	}
	if secs > 0 {
		load.CPUCores = cpu / secs
	}
	if requests > 0 {
		load.CPUMicrosPerReq = cpu * 1e6 / float64(requests)
	}
	return load
}

func memCmd(args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("loadgen mem", flag.ContinueOnError)
	fs.SetOutput(stderr)
	target := fs.String("target", "", "Name of the system under test.")
	pid := fs.Int("pid", 0, "PID of the root process.")
	out := fs.String("out", "-", "File to append the result line to. - writes to standard output.")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *target == "" || *pid <= 0 {
		return errors.New("the -target and -pid flags are necessary")
	}
	s, err := takeSnapshot(procFS(), *pid)
	if err != nil {
		return err
	}
	m := IdleMem{
		Kind:      "idle",
		Target:    *target,
		Processes: s.procs,
		RSSMiB:    float64(s.rssKiB) / 1024,
		PSSMiB:    float64(s.pssKiB) / 1024,
		Time:      time.Now().UTC().Truncate(time.Second),
	}
	fmt.Fprintf(stderr, "%s idle: %d processes, RSS %.1f MiB, PSS %.1f MiB\n", m.Target, m.Processes, m.RSSMiB, m.PSSMiB)
	return appendJSON(*out, m)
}
