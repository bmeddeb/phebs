//go:build linux

package t4013

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const maxLinuxProcessFileBytes = 4096

var errLinuxProcessNameTransition = errors.New("linux process command changed during resident observation")

type linuxProcessStat struct {
	snapshot processSnapshot
	state    string
	session  string
	exiting  bool // PF_EXITING: do_exit has begun, so the mm may already be gone.
}

// linuxPFExiting is the kernel PF_EXITING task flag in stat field 9.
const linuxPFExiting = 0x4

func readLinuxProcessFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, maxLinuxProcessFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxLinuxProcessFileBytes {
		return nil, errors.New("linux process record exceeds its bound")
	}
	return raw, nil
}

func parseLinuxProcessStat(pid int, raw []byte) (linuxProcessStat, error) {
	text := string(raw)
	start, end := strings.Index(text, "("), strings.LastIndex(text, ") ")
	if pid <= 0 || len(raw) > maxLinuxProcessFileBytes || start < 1 || end <= start+1 {
		return linuxProcessStat{}, errors.New("linux process stat is invalid")
	}
	fields := strings.Fields(text[end+2:])
	if len(fields) < 22 {
		return linuxProcessStat{}, errors.New("linux process stat is incomplete")
	}
	observedPID, pidErr := strconv.Atoi(strings.TrimSpace(text[:start]))
	parent, parentErr := strconv.Atoi(fields[1])
	token, tokenErr := strconv.ParseUint(fields[19], 10, 64)
	flags, flagsErr := strconv.ParseUint(fields[6], 10, 32)
	name := text[start+1 : end]
	if pidErr != nil || observedPID != pid || parentErr != nil || parent < 0 || parent == pid ||
		tokenErr != nil || token == 0 || flagsErr != nil || len(name) > 256 || len(fields[0]) != 1 || !strings.Contains("RSDTtXZxKWPI", fields[0]) {
		return linuxProcessStat{}, errors.New("linux process stat identity is invalid")
	}
	return linuxProcessStat{snapshot: processSnapshot{parent: parent, name: name,
		identityToken: strconv.FormatUint(token, 10)}, state: fields[0], session: fields[3],
		exiting: flags&linuxPFExiting != 0}, nil
}

func linuxProcessStatAt(procRoot string, pid int) (linuxProcessStat, error) {
	raw, err := readLinuxProcessFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ESRCH) {
			return linuxProcessStat{}, errors.Join(errProcessIdentityMissing, err)
		}
		return linuxProcessStat{}, fmt.Errorf("read Linux process identity: %w", err)
	}
	return parseLinuxProcessStat(pid, raw)
}

// stat/statm RSS is asynchronous on Linux. Use the kernel page-table rollup,
// bracketed by lifetime, parent and command observations, instead.
func linuxProcessResidentBytes(procRoot string, pid int, before linuxProcessStat) (processSnapshot, error) {
	return linuxProcessResidentBytesWithSession(procRoot, pid, before, false)
}

func linuxProcessResidentBytesWithSession(procRoot string, pid int, before linuxProcessStat, bindSession bool) (processSnapshot, error) {
	rss := int64(0)
	if !linuxProcessDefunct(before.state) {
		raw, err := readLinuxProcessFile(filepath.Join(procRoot, strconv.Itoa(pid), "smaps_rollup"))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ESRCH) {
				fresh, identityErr := linuxProcessStatAt(procRoot, pid)
				if errors.Is(identityErr, errProcessIdentityMissing) {
					return processSnapshot{}, identityErr
				}
				if identityErr == nil && fresh.snapshot.identityToken == before.snapshot.identityToken &&
					fresh.snapshot.parent == before.snapshot.parent && (!bindSession || fresh.session == before.session) && (linuxProcessDefunct(fresh.state) || fresh.exiting) {
					// An exiting task drops its mm before it turns Z; the kernel then
					// refuses smaps_rollup with ESRCH (PHEBS-59). Same lifetime, so RSS 0.
					return linuxResidentProcessRow(fresh, 0)
				}
			}
			return processSnapshot{}, fmt.Errorf("read Linux resident memory: %w", err)
		}
		rss, err = parseLinuxResidentBytes(raw)
		if err != nil {
			return processSnapshot{}, err
		}
	}
	after, err := linuxProcessStatAt(procRoot, pid)
	if err != nil {
		return processSnapshot{}, err
	}
	if before.snapshot.identityToken != after.snapshot.identityToken || before.snapshot.parent != after.snapshot.parent || bindSession && before.session != after.session ||
		linuxProcessDefunct(before.state) && !linuxProcessDefunct(after.state) {
		return processSnapshot{}, errors.New("linux process changed during resident memory observation")
	}
	if linuxProcessDefunct(after.state) {
		return linuxResidentProcessRow(after, 0)
	}
	if before.snapshot.name != after.snapshot.name {
		return processSnapshot{}, errLinuxProcessNameTransition
	}

	return linuxResidentProcessRow(after, rss)
}

func linuxProcessDefunct(state string) bool { return state == "Z" || state == "X" || state == "x" }

func linuxResidentProcessRow(stat linuxProcessStat, rss int64) (processSnapshot, error) {
	if len(stat.snapshot.name) > 16 {
		return processSnapshot{}, errors.New("linux selected process command exceeds its bound")
	}
	row := stat.snapshot
	row.rssBytes, row.coherent = rss, true
	return row, nil
}

// A command transition may invalidate one read without losing its lifetime or
// parent. Retry only that class of refusal, under the caller's same deadline.
// Denial, missing memory, lifetime/parent drift and exhausted retries stay fatal.
func collectLinuxResidentObservation(ctx context.Context, census linuxProcessStat,
	observe func(linuxProcessStat) (processSnapshot, error), refresh func() (linuxProcessStat, error),
) (processSnapshot, error) {
	before := census
	for attempt := 0; attempt < maxProcessSampleAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return processSnapshot{}, err
		}
		row, err := observe(before)
		if !errors.Is(err, errLinuxProcessNameTransition) || attempt == maxProcessSampleAttempts-1 {
			return row, err
		}
		before, err = refresh()
		if err != nil {
			return processSnapshot{}, err
		}
		if before.snapshot.identityToken != census.snapshot.identityToken || before.snapshot.parent != census.snapshot.parent {
			return processSnapshot{}, errors.New("linux process lifetime or parent changed during command transition")
		}
	}
	return processSnapshot{}, errLinuxProcessNameTransition
}

func parseLinuxResidentBytes(raw []byte) (int64, error) {
	if len(raw) == 0 || len(raw) > maxLinuxProcessFileBytes {
		return 0, errors.New("linux resident memory record is invalid")
	}
	found := false
	var rss int64
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "Rss:" {
			continue
		}
		if found || len(fields) != 3 || fields[2] != "kB" {
			return 0, errors.New("linux resident memory record is invalid")
		}
		value, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || value < 0 || value > (1<<63-1)/1024 {
			return 0, errors.New("linux resident memory overflow or invalid value")
		}
		rss, found = value*1024, true
	}
	if !found {
		return 0, errors.New("linux resident memory is unavailable")
	}
	return rss, nil
}

func nativeProcessSnapshotProbe() func(context.Context, int) ([]int, map[int]processSnapshot, error) {
	return func(ctx context.Context, root int) ([]int, map[int]processSnapshot, error) {
		return linuxProcessSnapshotAt(ctx, "/proc", root)
	}
}

// One bounded host PID census, followed by root-first traversal. Sequential
// reads do not establish an atomic tree or a complete history of short children.
func linuxProcessSnapshotAt(ctx context.Context, procRoot string, root int) ([]int, map[int]processSnapshot, error) {
	pids, rows, _, err := linuxProcessSnapshotWithSessionAt(ctx, procRoot, root, 0)
	return pids, rows, err
}

func linuxProcessSnapshotWithSessionAt(ctx context.Context, procRoot string, root, session int) ([]int, map[int]processSnapshot, []int, error) {
	if ctx == nil || root <= 0 {
		return nil, nil, nil, errors.New("linux process snapshot scope is invalid")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	entries, err := readLinuxProcessCensus(procRoot)
	if err != nil {
		return nil, nil, nil, err
	}
	stats := make(map[int]linuxProcessStat)
	children := make(map[int][]int)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		pid, parseErr := strconv.Atoi(entry.Name())
		if parseErr != nil || pid <= 0 {
			continue
		}
		stat, err := linuxProcessStatAt(procRoot, pid)
		if errors.Is(err, errProcessIdentityMissing) {
			continue
		}
		if err != nil {
			return nil, nil, nil, err
		}
		stats[pid] = stat
		children[stat.snapshot.parent] = append(children[stat.snapshot.parent], pid)
	}

	queue := []int{root}
	pids := []int{root}
	rows := make(map[int]processSnapshot)
	if _, present := stats[root]; !present {
		return pids, rows, nil, nil
	}
	seen := map[int]bool{root: true}
	var cohort []int
	var cohortIDs map[int]bool
	if session > 0 {
		cohortIDs = make(map[int]bool)
		sessionToken := strconv.Itoa(session)
		for pid, stat := range stats {
			if stat.session == sessionToken {
				cohort = append(cohort, pid)
				cohortIDs[pid] = true
			}
		}
		sort.Ints(cohort)
		if len(cohort) > MaxNativeProcessRecords {
			return nil, nil, nil, errors.New("linux process cohort exceeds its bound")
		}
	}
	next := 0
	extra := false
	for index := 0; index < len(queue) || next < len(cohort); {
		if index == len(queue) {
			pid := cohort[next]
			next++
			if seen[pid] {
				continue
			}
			if len(queue) >= MaxNativeProcessRecords {
				return nil, nil, nil, errors.New("linux process union exceeds its bound")
			}
			seen[pid] = true
			queue = append(queue, pid)
			extra = true
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		pid := queue[index]
		if extra && !cohortIDs[pid] {
			cohortIDs[pid] = true
			cohort = append(cohort, pid)
		}
		observed, err := collectLinuxResidentObservation(ctx, stats[pid],
			func(before linuxProcessStat) (processSnapshot, error) {
				return linuxProcessResidentBytesWithSession(procRoot, pid, before, session > 0)
			},
			func() (linuxProcessStat, error) {
				fresh, e := linuxProcessStatAt(procRoot, pid)
				if e == nil && session > 0 && fresh.session != stats[pid].session {
					return linuxProcessStat{}, errors.New("linux process cohort session changed")
				}
				return fresh, e
			})
		if errors.Is(err, errProcessIdentityMissing) {
			if session > 0 && stats[pid].session == strconv.Itoa(session) {
				return nil, nil, nil, err // No cohort disappearance is an owned retirement.
			}
			if pid == root {
				return []int{root}, map[int]processSnapshot{}, nil, nil
			}
			index++
			continue
		}
		if err != nil {
			return nil, nil, nil, err
		}
		if pid != root {
			pids = append(pids, pid)
		}
		rows[pid] = observed
		sort.Ints(children[pid])
		for _, child := range children[pid] {
			if seen[child] && cohortIDs[child] {
				continue // A wrapped PID may select an orphan before its current parent.
			}
			if seen[child] || len(queue) >= MaxNativeProcessRecords {
				return nil, nil, nil, errors.New("linux descendant census is duplicate or exceeds its bound")
			}
			seen[child] = true
			queue = append(queue, child)
		}
		index++
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	sort.Ints(cohort)
	return pids, rows, cohort, nil
}

// readLinuxProcessCensus reads one bounded host PID directory without opening a
// single per-process file, so a PID that vanishes mid-census costs nothing here
// and every caller must confirm each identity it keeps. A directory holding more
// entries than the bound refuses instead of truncating.
func readLinuxProcessCensus(procRoot string) ([]os.DirEntry, error) {
	dir, err := os.Open(procRoot)
	if err != nil {
		return nil, fmt.Errorf("open Linux process census: %w", err)
	}
	entries, readErr := dir.ReadDir(maxProcessSnapshotRows + 1)
	// A failed close is never the benign short read that ReadDir(n>0) reports as
	// io.EOF, so it is returned alone and wrapped: joining both would keep the
	// close failure errors.Is(err, io.EOF)-matchable and misclassify it as a
	// completed read at a boundary that separates causes.
	if closeErr := dir.Close(); closeErr != nil {
		return nil, fmt.Errorf("close Linux process census: %w", closeErr)
	}
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return nil, fmt.Errorf("read Linux process census: %w", readErr)
	}
	if len(entries) > maxProcessSnapshotRows {
		return nil, errors.New("linux process census exceeds its bound")
	}
	return entries, nil
}

// linuxHostProcessPIDs names every positive integer entry in one bounded host
// census. The order is the directory's own, not ascending PID order, so callers
// may only rely on membership; duplicate names cannot occur because a directory
// cannot hold two entries with one name.
func linuxHostProcessPIDs(procRoot string) ([]int, error) {
	entries, err := readLinuxProcessCensus(procRoot)
	if err != nil {
		return nil, err
	}
	pids := make([]int, 0, len(entries))
	for _, entry := range entries {
		pid, parseErr := strconv.Atoi(entry.Name())
		if parseErr != nil || pid <= 0 {
			continue
		}
		pids = append(pids, pid)
	}
	return pids, nil
}

// linuxProcessDefunctStatus reports whether one native lifetime is dead but not
// yet reaped. present is false once the lifetime is gone; a denied or malformed
// record refuses rather than guessing liveness.
func linuxProcessDefunctStatus(pid int) (bool, bool, error) {
	if pid <= 0 {
		return false, false, errors.New("T40.13 process identity is invalid")
	}
	stat, err := linuxProcessStatAt("/proc", pid)
	if errors.Is(err, errProcessIdentityMissing) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return linuxProcessDefunct(stat.state), true, nil
}

// linuxProcessObservation returns one individually coherent native record for a
// single PID, bracketing the resident-memory read with lifetime, parent and
// command observations so the shared session fence can compare identity tokens
// before and after. A vanished lifetime propagates errProcessIdentityMissing;
// a denial, drift or malformed record refuses. The bounded deadline keeps one
// refused command transition from outliving the poll that requested it.
func linuxProcessObservation(pid int) (processSnapshot, error) {
	if pid <= 0 {
		return processSnapshot{}, errors.New("T40.13 native process PID is invalid")
	}
	ctx, cancel := context.WithTimeout(context.Background(), processProbeTimeout)
	defer cancel()
	census, err := linuxProcessStatAt("/proc", pid)
	if err != nil {
		return processSnapshot{}, err
	}
	return collectLinuxResidentObservation(ctx, census,
		func(before linuxProcessStat) (processSnapshot, error) {
			return linuxProcessResidentBytes("/proc", pid, before)
		},
		func() (linuxProcessStat, error) { return linuxProcessStatAt("/proc", pid) })
}
