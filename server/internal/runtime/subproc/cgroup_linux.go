//go:build linux

package subproc

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/containerd/cgroups/v3"
	"github.com/containerd/cgroups/v3/cgroup2"
)

const cgroupMount = "/sys/fs/cgroup"

var (
	_ iCgroupTree    = (*cgroupTree)(nil)
	_ iInstanceGroup = (*instanceCgroup)(nil)
)

// cgroupTree is the cgroup v2 group that per-instance groups live under.
type cgroupTree struct {
	parent    string
	lim       cgroupLimits
	hasMemory bool
	hasCPU    bool
	hasPIDs   bool
}

// instanceCgroup is one instance process's own group.
type instanceCgroup struct{ m *cgroup2.Manager }

func newCgroupTree(parent string, lim cgroupLimits) (iCgroupTree, error) {
	if cgroups.Mode() != cgroups.Unified {
		return nil, errors.New("no cgroup v2 unified hierarchy at " + cgroupMount)
	}
	if parent == "" {
		self, err := cgroup2.NestedGroupPath("")
		if err != nil {
			return nil, err
		}
		parent = self
		// cgroup v2 only lets a group without member processes hand
		// controllers to its children, so the supervisor steps into a
		// leaf of its own group first.
		if path.Base(self) == "supervisor" {
			parent = path.Dir(self)
		} else {
			leaf := path.Join(self, "supervisor")
			m, err := loadGroup(leaf)
			if err != nil {
				return nil, err
			}
			if err := m.AddProc(uint64(os.Getpid())); err != nil {
				return nil, fmt.Errorf("move supervisor into %s: %w", leaf, err)
			}
		}
	}
	m, err := loadGroup(parent)
	if err != nil {
		return nil, err
	}
	// The supervisor never writes above parent: whoever set it up (root,
	// or docker/worker-entrypoint.sh for an unprivileged supervisor) must
	// have handed it the required controllers.
	ctrls, err := m.Controllers()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(cgroupMount, parent)
	enableCtrl := func(name string, required bool) (bool, error) {
		if !slices.Contains(ctrls, name) {
			if required {
				return false, fmt.Errorf("%s controller not delegated to %s: enable +%s in its parent's cgroup.subtree_control", name, parent, name)
			}
			slog.Warn("cgroup controller not delegated; skipping cap", "controller", name, "parent", parent)
			return false, nil
		}
		if err := os.WriteFile(filepath.Join(dir, "cgroup.subtree_control"), []byte("+"+name), 0); err != nil {
			if required {
				return false, fmt.Errorf("enable %s controller under %s: %w", name, parent, err)
			}
			slog.Warn("could not enable cgroup controller; skipping cap", "controller", name, "parent", parent, "err", err)
			return false, nil
		}
		return true, nil
	}

	var hasMem, hasCPU, hasPIDs bool
	if lim.MemoryMax > 0 {
		hasMem, err = enableCtrl("memory", true)
		if err != nil {
			return nil, err
		}
	}
	if lim.CPUQuotaUS > 0 {
		hasCPU, err = enableCtrl("cpu", lim.MemoryMax == 0 && lim.PIDsMax == 0)
		if err != nil {
			return nil, err
		}
	}
	if lim.PIDsMax > 0 {
		hasPIDs, err = enableCtrl("pids", lim.MemoryMax == 0 && lim.CPUQuotaUS == 0)
		if err != nil {
			return nil, err
		}
	}
	if !hasMem && !hasCPU && !hasPIDs {
		return nil, errors.New("no requested cgroup v2 controllers available")
	}

	// Groups left by a previous supervisor are empty once their children
	// saw stdin EOF; rmdir only succeeds on empty groups.
	stale, _ := filepath.Glob(filepath.Join(dir, "cs-inst-*"))
	for _, d := range stale {
		_ = os.Remove(d)
	}
	return &cgroupTree{
		parent:    parent,
		lim:       lim,
		hasMemory: hasMem,
		hasCPU:    hasCPU,
		hasPIDs:   hasPIDs,
	}, nil
}

// loadGroup creates group (relative to the mount) if missing and binds a
// manager to it. Unlike cgroup2.NewManager it never writes the
// ancestors' cgroup.subtree_control, which an unprivileged supervisor
// cannot open.
func loadGroup(group string) (*cgroup2.Manager, error) {
	if err := os.MkdirAll(filepath.Join(cgroupMount, group), 0o755); err != nil {
		return nil, err
	}
	return cgroup2.Load(group, cgroup2.WithMountpoint(cgroupMount))
}

func (t *cgroupTree) create(name string) (iInstanceGroup, error) {
	group := path.Join(t.parent, name)
	m, err := loadGroup(group)
	if err != nil {
		return nil, err
	}
	res := &cgroup2.Resources{}
	if t.hasMemory && t.lim.MemoryMax > 0 {
		maxMem := t.lim.MemoryMax
		res.Memory = &cgroup2.Memory{Max: &maxMem}
	}
	if t.hasCPU && t.lim.CPUQuotaUS > 0 {
		q, p := t.lim.CPUQuotaUS, t.lim.CPUPeriodUS
		res.CPU = &cgroup2.CPU{Max: cgroup2.NewCPUMax(&q, &p)}
	}
	if t.hasPIDs && t.lim.PIDsMax > 0 {
		res.Pids = &cgroup2.Pids{Max: t.lim.PIDsMax}
	}
	if err := m.Update(res); err != nil {
		_ = m.Delete()
		return nil, err
	}
	// Without swap.max = 0 a child over memory.max swaps instead of being
	// OOM-killed. The file is absent only without swap accounting.
	if t.hasMemory && t.lim.MemoryMax > 0 {
		err = os.WriteFile(filepath.Join(cgroupMount, group, "memory.swap.max"), []byte("0"), 0)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			_ = m.Delete()
			return nil, err
		}
	}
	return &instanceCgroup{m: m}, nil
}

func (g *instanceCgroup) add(pid int) error {
	return g.m.AddProc(uint64(pid))
}

func (g *instanceCgroup) remove() {
	_ = g.m.Delete()
}

func (g *instanceCgroup) inspect() InspectResult {
	st, err := g.m.StatFiltered(cgroup2.StatMemory)
	if err != nil || st.Memory == nil {
		return InspectResult{}
	}
	// UsageLimit is memory.max ("max" reads as math.MaxUint64, reported
	// as 0 = unlimited), Usage is memory.current, MaxUsage is memory.peak
	// (0 on kernels before 5.19).
	limit := st.Memory.UsageLimit
	if limit == math.MaxUint64 {
		limit = 0
	}
	return InspectResult{MemoryMax: limit, MemoryUsage: st.Memory.Usage, MemoryPeak: st.Memory.MaxUsage}
}
