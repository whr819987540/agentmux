package provider

import (
	"io"
	"os"
)

// readSmallProcFile reads a small /proc file (comm, task/<tid>/children) with a
// single read(2) in the common case. os.ReadFile always issues a second read to
// observe EOF, which doubled the syscalls of the per-thread children scan. A read
// shorter than the buffer means EOF for both procfs seq files and regular files;
// a full buffer falls back to reading the rest.
func readSmallProcFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, 512)
	n, err := f.Read(buf)
	if err != nil {
		if err == io.EOF {
			return buf[:0], nil
		}
		return nil, err
	}
	if n < len(buf) {
		return buf[:n], nil
	}
	rest, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	return append(buf[:n], rest...), nil
}

// procView memoizes the /proc reads made while inspecting ONE tmux pane.
//
// Registry.InspectPane asks every provider whether it matches a pane and then
// asks the matching provider to inspect it. Each of those steps used to walk the
// pane's process tree on its own (every thread's /proc/<pid>/task/<tid>/children
// plus comm/cmdline/exe of every descendant), so a single pane was scanned two
// or three times per 2-second poll. A procView lives only for one InspectPane
// call, so results are exactly as fresh as before; it just stops re-reading the
// same files within that call.
//
// A procView is not safe for concurrent use; it is created and used by a single
// goroutine.
type procView struct {
	root     string
	children map[int][]int
	comm     map[int]string
	cmdline  map[int][]string
	exe      map[int]string
	desc     map[int][]int
	depth    map[int]map[int]int
}

func newProcView(root string) *procView {
	return &procView{
		root:     root,
		children: make(map[int][]int),
		comm:     make(map[int]string),
		cmdline:  make(map[int][]string),
		exe:      make(map[int]string),
		desc:     make(map[int][]int),
		depth:    make(map[int]map[int]int),
	}
}

func (v *procView) Children(pid int) []int {
	if c, ok := v.children[pid]; ok {
		return c
	}
	c := readProcChildren(v.root, pid)
	v.children[pid] = c
	return c
}

func (v *procView) Comm(pid int) string {
	if c, ok := v.comm[pid]; ok {
		return c
	}
	c := readProcComm(v.root, pid)
	v.comm[pid] = c
	return c
}

// Cmdline returns the memoized argv of pid. Callers must not modify the slice.
func (v *procView) Cmdline(pid int) []string {
	if c, ok := v.cmdline[pid]; ok {
		return c
	}
	c := readProcCmdline(v.root, pid)
	v.cmdline[pid] = c
	return c
}

func (v *procView) Exe(pid int) string {
	if e, ok := v.exe[pid]; ok {
		return e
	}
	e := readProcExe(v.root, pid)
	v.exe[pid] = e
	return e
}

// Descendants returns rootPID followed by its descendants in BFS order, bounded by
// procMaxDepth / procMaxVisitedPIDs. Callers must not modify the slice.
func (v *procView) Descendants(rootPID int) []int {
	if d, ok := v.desc[rootPID]; ok {
		return d
	}
	d := collectDescendantPIDs(v.Children, rootPID, procMaxDepth, procMaxVisitedPIDs)
	v.desc[rootPID] = d
	return d
}

// Depth returns how many levels below rootPID its descendant pid is (0 = rootPID itself
// or unknown), from the children already read by Descendants.
func (v *procView) Depth(rootPID, pid int) int {
	d, ok := v.depth[rootPID]
	if !ok {
		d = map[int]int{rootPID: 0}
		for _, p := range v.Descendants(rootPID) {
			for _, c := range v.children[p] {
				if _, seen := d[c]; !seen {
					d[c] = d[p] + 1
				}
			}
		}
		v.depth[rootPID] = d
	}
	return d[pid]
}

// procViewSet hands out one procView per proc root (providers may be configured
// with different roots, e.g. in tests).
type procViewSet map[string]*procView

func (s procViewSet) get(root string) *procView {
	if v, ok := s[root]; ok {
		return v
	}
	v := newProcView(root)
	s[root] = v
	return v
}

// procViewInspector is implemented by built-in providers so Registry.InspectPane
// can share one procView between MatchCommand and InspectPane of all providers.
type procViewInspector interface {
	procRootDir() string
	matchCommandIn(v *procView, paneCmd string, panePID int) bool
	// classifyProcIn reports whether pid is one of this provider's agent processes, and
	// if so whether it is only an auxiliary (helper) one.
	classifyProcIn(v *procView, pid int) (agent, helper bool)
	inspectPaneIn(v *procView, paneCmd string, panePID int, paneTitle string) (*DetectedSession, error)
}
