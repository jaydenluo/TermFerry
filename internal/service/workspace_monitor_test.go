package service

import (
	"reflect"
	"testing"
)

func TestParseMonitorDiskMounts(t *testing.T) {
	input := `@@disk
Filesystem Type 1024-blocks Used Available Capacity Mounted on
/dev/root ext4 80000 55000 25000 69% /
/dev/data xfs 50000 41000 9000 82% /data files
/dev/efi vfat 200 6 194 3% /boot/efi
overlay overlay 80000 55000 25000 69% /var/lib/docker/overlay2/container-a/merged
overlay overlay 80000 55000 25000 69% /var/lib/docker/overlay2/container-b/merged
overlay overlay 80000 55000 25000 69% /custom container storage/merged
/dev/storage ext4 80000 55000 25000 69% /var/lib/docker
`
	want := []MonitorDisk{
		{Mount: "/", Total: 80000 * 1024, Used: 55000 * 1024, Available: 25000 * 1024, UsedPercent: 69},
		{Mount: "/data files", Total: 50000 * 1024, Used: 41000 * 1024, Available: 9000 * 1024, UsedPercent: 82},
		{Mount: "/boot/efi", Total: 200 * 1024, Used: 6 * 1024, Available: 194 * 1024, UsedPercent: 3},
		{Mount: "/var/lib/docker", Total: 80000 * 1024, Used: 55000 * 1024, Available: 25000 * 1024, UsedPercent: 69},
	}
	if got := parseMonitor(input).Disks; !reflect.DeepEqual(got, want) {
		t.Fatalf("disk mounts = %+v, want %+v", got, want)
	}
}

func TestParseMonitorOverlayRoot(t *testing.T) {
	input := "@@disk\noverlay overlay 80000 55000 25000 69% /\n"
	want := []MonitorDisk{{Mount: "/", Total: 80000 * 1024, Used: 55000 * 1024, Available: 25000 * 1024, UsedPercent: 69}}
	if got := parseMonitor(input).Disks; !reflect.DeepEqual(got, want) {
		t.Fatalf("disk mounts = %+v, want %+v", got, want)
	}
}
