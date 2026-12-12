//go:build !linux

package subproc

import "errors"

func newCgroupTree(string, cgroupLimits) (iCgroupTree, error) {
	return nil, errors.New("per-instance cgroup limits need Linux cgroup v2")
}
