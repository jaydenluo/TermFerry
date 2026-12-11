package service

import "testing"

func TestCollectorHostMemory(t *testing.T) {
	const report = `{"interval":60,"days":7,"latest":[]}`
	for _, tc := range []struct {
		name, payload string
		want          uint64
	}{
		{"host memory", "TERMFERRY_HOST_MEMORY 8589934592\n" + report, 8589934592},
		{"memory unavailable", report, 0},
		{"invalid memory", "TERMFERRY_HOST_MEMORY invalid\n" + report, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			total, got := collectorHostMemory(tc.payload)
			if total != tc.want || got != report {
				t.Fatalf("got (%d, %q), want (%d, %q)", total, got, tc.want, report)
			}
		})
	}
}
