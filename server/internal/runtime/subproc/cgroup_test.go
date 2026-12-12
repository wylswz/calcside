package subproc

import "testing"

func TestParseCPUMax(t *testing.T) {
	for _, tc := range []struct {
		in      string
		quota   int64
		period  uint64
		wantErr bool
	}{
		{"", 0, 0, false},
		{"max", 0, 0, false},
		{"max 100000", 0, 0, false},
		{"50000 100000", 50000, 100000, false},
		{"100000 100000", 100000, 100000, false},
		{"0 100000", 0, 0, true},
		{"-1 100000", 0, 0, true},
		{"100000 10", 0, 0, true},
		{"100000", 0, 0, true},
		{"abc 100000", 0, 0, true},
	} {
		q, p, err := parseCPUMax(tc.in)
		if (err != nil) != tc.wantErr {
			t.Fatalf("parseCPUMax(%q): err=%v wantErr=%v", tc.in, err, tc.wantErr)
		}
		if err == nil && (q != tc.quota || p != tc.period) {
			t.Fatalf("parseCPUMax(%q) = (%d, %d), want (%d, %d)", tc.in, q, p, tc.quota, tc.period)
		}
	}
}

func TestSupervisorRejectsInvalidCgroupOptions(t *testing.T) {
	if _, err := New(Options{CPUMax: "bogus"}); err == nil {
		t.Fatal("expected invalid CPUMax error")
	}
	if _, err := New(Options{PIDsMax: -5}); err == nil {
		t.Fatal("expected invalid PIDsMax error")
	}
}
