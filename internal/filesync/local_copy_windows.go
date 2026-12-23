package filesync

import (
	"context"
	"encoding/binary"
	"strconv"
	"strings"

	"golang.org/x/sys/windows"
)

func inspectDisk(_ context.Context, dir string) diskInfo {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return diskInfo{}
	}
	var mount [32768]uint16
	var volume [64]uint16
	if windows.GetVolumePathName(p, &mount[0], uint32(len(mount))) != nil ||
		windows.GetDriveType(&mount[0]) != windows.DRIVE_FIXED ||
		windows.GetVolumeNameForVolumeMountPoint(&mount[0], &volume[0], uint32(len(volume))) != nil {
		return diskInfo{}
	}
	d := diskInfo{volume: strings.TrimSuffix(windows.UTF16ToString(volume[:]), "\\")}
	name, err := windows.UTF16PtrFromString(d.volume)
	if err != nil {
		return d
	}
	handle, err := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return d
	}
	defer windows.CloseHandle(handle)
	// STORAGE_DEVICE_NUMBER identifies the disk independently of the partition.
	const getDeviceNumber = 0x2d1080
	const queryProperty = 0x2d1400
	var out [12]byte
	var n uint32
	if windows.DeviceIoControl(handle, getDeviceNumber, nil, 0, &out[0], 12, &n, nil) == nil && n >= 12 {
		if number := binary.LittleEndian.Uint32(out[4:8]); number != 0xffffffff {
			d.device = strconv.FormatUint(uint64(number), 10)
		}
	}
	// StorageDeviceSeekPenaltyProperty, PropertyStandardQuery.
	query := [12]byte{7}
	if windows.DeviceIoControl(handle, queryProperty, &query[0], 12, &out[0], 12, &n, nil) == nil && n >= 9 {
		if out[8] == 0 {
			d.kind = solidState
		} else {
			d.kind = rotatingDisk
		}
	}
	return d
}
