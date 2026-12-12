package subproc

import (
	"fmt"
	"strconv"
	"strings"
)

type InspectResult struct {
	MemoryMax   uint64
	MemoryUsage uint64
	MemoryPeak  uint64
}

type cgroupLimits struct {
	MemoryMax   int64
	CPUQuotaUS  int64
	CPUPeriodUS uint64
	PIDsMax     int64
}

func (l cgroupLimits) enabled() bool {
	return l.MemoryMax > 0 || l.CPUQuotaUS > 0 || l.PIDsMax > 0
}

// parseCPUMax parses a cgroup v2 cpu.max specification:
// empty or "max" disables CPU throttling; otherwise "<quota_us> <period_us>"
// with positive integers (e.g. "100000 100000" for 1 vCPU).
func parseCPUMax(spec string) (quota int64, period uint64, err error) {
	s := strings.TrimSpace(spec)
	if s == "" || s == "max" {
		return 0, 0, nil
	}
	parts := strings.Fields(s)
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("subproc: invalid cpu_max %q (want '<quota_us> <period_us>' or 'max')", spec)
	}
	if parts[0] == "max" {
		return 0, 0, nil
	}
	q, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || q <= 0 {
		return 0, 0, fmt.Errorf("subproc: invalid cpu_max quota %q", parts[0])
	}
	p, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil || p < 1000 || p > 1_000_000 {
		return 0, 0, fmt.Errorf("subproc: invalid cpu_max period %q (must be 1000..1000000 us)", parts[1])
	}
	return q, p, nil
}

type iInstanceGroup interface {
	inspect() InspectResult
	add(pid int) error
	remove()
}

type iCgroupTree interface {
	create(name string) (iInstanceGroup, error)
}

// noCgroup is the group of an instance that runs without cgroup caps.
type noCgroup struct{}

func (noCgroup) add(int) error { return nil }

func (noCgroup) remove() {}

func (noCgroup) inspect() InspectResult { return InspectResult{} }
