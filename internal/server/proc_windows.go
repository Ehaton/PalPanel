//go:build windows

package server

import (
	"context"
	"encoding/binary"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modkernel32              = windows.NewLazySystemDLL("kernel32.dll")
	procGetProcessMemoryInfo = modkernel32.NewProc("K32GetProcessMemoryInfo")
	modiphlpapi              = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetExtendedUdpTable  = modiphlpapi.NewProc("GetExtendedUdpTable")
)

type processMemoryCounters struct {
	cb                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

// findProcess returns the first process whose image name matches name (case-insensitive).
func findProcess(name string) (*Proc, error) {
	if name == "" {
		return nil, nil
	}
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snap)
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	for err = windows.Process32First(snap, &pe); err == nil; err = windows.Process32Next(snap, &pe) {
		if !strings.EqualFold(windows.UTF16ToString(pe.ExeFile[:]), name) {
			continue
		}
		p := &Proc{PID: int(pe.ProcessID)}
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_VM_READ, false, pe.ProcessID)
		if err != nil {
			return p, nil
		}
		var created, exited, kernel, user windows.Filetime
		if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) == nil {
			p.StartedAt = time.Unix(0, created.Nanoseconds())
		}
		var mc processMemoryCounters
		mc.cb = uint32(unsafe.Sizeof(mc))
		if r, _, _ := procGetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&mc)), uintptr(mc.cb)); r != 0 {
			p.MemoryMB = int(mc.WorkingSetSize / (1 << 20))
		}
		windows.CloseHandle(h)
		return p, nil
	}
	return nil, nil
}

func killPID(ctx context.Context, pid int) {
	exec.CommandContext(ctx, "taskkill", "/F", "/T", "/PID", strconv.Itoa(pid)).Run()
}

// udpListening reports whether anything has UDP port open (IPv4 or IPv6), using
// GetExtendedUdpTable rather than probing the port, which could race the server's own bind.
func udpListening(port int) (bool, bool) {
	for _, af := range []uint32{windows.AF_INET, windows.AF_INET6} {
		var size uint32
		procGetExtendedUdpTable.Call(0, uintptr(unsafe.Pointer(&size)), 0, uintptr(af), 0, 0)
		if size == 0 {
			continue
		}
		buf := make([]byte, size)
		r, _, _ := procGetExtendedUdpTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0, uintptr(af), 0, 0)
		if r != 0 {
			return false, false
		}
		n := binary.LittleEndian.Uint32(buf)
		// MIB_UDPROW is addr(4)+port(4); MIB_UDP6ROW is addr(16)+scope(4)+port(4)
		rowSize, portOff := 8, 4
		if af == windows.AF_INET6 {
			rowSize, portOff = 24, 20
		}
		for i := 0; i < int(n); i++ {
			off := 4 + i*rowSize + portOff
			if off+4 > len(buf) {
				break
			}
			raw := binary.LittleEndian.Uint32(buf[off:])
			// The port is stored in network byte order in the low 16 bits
			if int((raw&0xff)<<8|(raw>>8)&0xff) == port {
				return true, true
			}
		}
	}
	return false, true
}
