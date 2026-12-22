package main

import (
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"
)

var (
	k32         = syscall.NewLazyDLL("kernel32.dll")
	u32         = syscall.NewLazyDLL("user32.dll")
	pFeature    = k32.NewProc("IsProcessorFeaturePresent")
	pMem        = k32.NewProc("GlobalMemoryStatusEx")
	pPower      = k32.NewProc("GetSystemPowerStatus")
	pCreateJob  = k32.NewProc("CreateJobObjectW")
	pSetJob     = k32.NewProc("SetInformationJobObject")
	pAssignJob  = k32.NewProc("AssignProcessToJobObject")
	pMessageBox = u32.NewProc("MessageBoxW")
	job         uintptr
)

type jobLimits struct {
	PerProcess, PerJob      int64
	LimitFlags              uint32
	MinWS, MaxWS            uintptr
	ActiveProcess           uint32
	Affinity                uintptr
	PriorityClass, Schedule uint32
	IO                      [6]uint64
	ProcMem, JobMem         uintptr
	PeakProc, PeakJob       uintptr
}

func init() {
	// Kill-on-close job: Windows ends the AI engine even if Potts crashes.
	job, _, _ = pCreateJob.Call(0, 0)
	l := jobLimits{LimitFlags: 0x2000}
	pSetJob.Call(job, 9, uintptr(unsafe.Pointer(&l)), unsafe.Sizeof(l))
}

func cpuFast() bool { r, _, _ := pFeature.Call(40); return r != 0 } // AVX2

func memInfo() (total, free uint64) {
	var m struct {
		Len, Load                             uint32
		Total, Avail, TP, AP, TV, AV, AvailEx uint64
	}
	m.Len = uint32(unsafe.Sizeof(m))
	pMem.Call(uintptr(unsafe.Pointer(&m)))
	return m.Total, m.Avail
}

func powerInfo() (battery int, charging bool) {
	var p struct {
		AC, Flag, Percent, Sys byte
		Life, Full             uint32
	}
	pPower.Call(uintptr(unsafe.Pointer(&p)))
	if p.Percent > 100 || p.Flag&128 != 0 {
		return -1, true
	}
	return int(p.Percent), p.AC == 1
}

func runChild(cmd *exec.Cmd, started func(error)) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000 | 0x00004000} // no console, below-normal priority
	err := cmd.Start()
	if err == nil {
		if h, e := syscall.OpenProcess(0x0101, false, uint32(cmd.Process.Pid)); e == nil { // SET_QUOTA|TERMINATE
			pAssignJob.Call(job, uintptr(h))
			syscall.CloseHandle(h)
		}
	}
	started(err)
	if err != nil {
		return err
	}
	return cmd.Wait()
}

func openWindow(url, dataDir string) bool {
	for _, root := range []string{os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramFiles"), os.Getenv("LOCALAPPDATA")} {
		for _, p := range []string{`Microsoft\Edge\Application\msedge.exe`, `Google\Chrome\Application\chrome.exe`} {
			exe := filepath.Join(root, p)
			if root == "" {
				continue
			}
			if _, err := os.Stat(exe); err != nil {
				continue
			}
			t := time.Now()
			cmd := exec.Command(exe, "--app="+url, "--user-data-dir="+filepath.Join(dataDir, "window"), "--no-first-run", "--disable-background-mode", "--no-default-browser-check", "--window-size=1100,780")
			err := cmd.Run()
			if time.Since(t) > 5*time.Second {
				return true
			}
			if err == nil {
				return false // handed over to a window that is already open
			}
			log.Print("window: ", err)
		}
	}
	exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	return false
}

func fatalBox(msg string) {
	log.Print(msg)
	t, _ := syscall.UTF16PtrFromString(msg)
	c, _ := syscall.UTF16PtrFromString("Potts")
	pMessageBox.Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)), 0x10)
	os.Exit(1)
}

func openURL(u string) { exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start() }

var pDisk = k32.NewProc("GetDiskFreeSpaceExW")

func diskFree(dir string) int64 {
	var free int64
	p, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return -1
	}
	if r, _, _ := pDisk.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&free)), 0, 0); r == 0 {
		return -1
	}
	return free
}
