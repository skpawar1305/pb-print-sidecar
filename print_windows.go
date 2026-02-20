//go:build windows

package main

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/kardianos/service"
	"golang.org/x/sys/windows"
)

// ── Windows Raw Print (native winspool.drv) ───────────────────────────────────

var (
	winspoolDrv      = windows.NewLazySystemDLL("winspool.drv")
	procOpenPrinter  = winspoolDrv.NewProc("OpenPrinterW")
	procClosePrinter = winspoolDrv.NewProc("ClosePrinter")
	procStartDocPrt  = winspoolDrv.NewProc("StartDocPrinterW")
	procEndDocPrt    = winspoolDrv.NewProc("EndDocPrinter")
	procStartPagePrt = winspoolDrv.NewProc("StartPagePrinter")
	procEndPagePrt   = winspoolDrv.NewProc("EndPagePrinter")
	procWritePrinter = winspoolDrv.NewProc("WritePrinter")
)

type docInfoW struct {
	pDocName  *uint16
	pOutFile  *uint16
	pDataType *uint16
}

func printRaw(data []byte, printerName string) error {
	pName, err := windows.UTF16PtrFromString(printerName)
	if err != nil {
		return fmt.Errorf("bad printer name: %w", err)
	}

	var hPrinter uintptr
	r, _, err := procOpenPrinter.Call(
		uintptr(unsafe.Pointer(pName)),
		uintptr(unsafe.Pointer(&hPrinter)),
		0,
	)
	if r == 0 {
		return fmt.Errorf("OpenPrinter failed: %w", err)
	}
	defer procClosePrinter.Call(hPrinter)

	docName, _ := windows.UTF16PtrFromString("RAW Label")
	dataType, _ := windows.UTF16PtrFromString("RAW")
	di := docInfoW{pDocName: docName, pDataType: dataType}

	r, _, err = procStartDocPrt.Call(hPrinter, 1, uintptr(unsafe.Pointer(&di)))
	if r == 0 {
		return fmt.Errorf("StartDocPrinter failed: %w", err)
	}
	defer procEndDocPrt.Call(hPrinter)

	r, _, err = procStartPagePrt.Call(hPrinter)
	if r == 0 {
		return fmt.Errorf("StartPagePrinter failed: %w", err)
	}
	defer procEndPagePrt.Call(hPrinter)

	var written uint32
	r, _, err = procWritePrinter.Call(
		hPrinter,
		uintptr(unsafe.Pointer(&data[0])),
		uintptr(len(data)),
		uintptr(unsafe.Pointer(&written)),
	)
	if r == 0 {
		return fmt.Errorf("WritePrinter failed: %w", err)
	}
	if int(written) != len(data) {
		return fmt.Errorf("WritePrinter: wrote %d of %d bytes", written, len(data))
	}
	return nil
}

func printPDF(pdfPath, printerName string) error {
	exePath, _ := filepath.Abs("SumatraPDF-3.5.2-64.exe")
	out, err := exec.Command(exePath, "-print-to", printerName, pdfPath).CombinedOutput()
	if err != nil {
		return fmt.Errorf("SumatraPDF: %w (output: %s)", err, bytes.TrimSpace(out))
	}
	return nil
}

// svcOptions returns Windows-specific service manager options.
func svcOptions() service.KeyValue {
	return service.KeyValue{
		"StartType":        "automatic",
		"DelayedAutoStart": true,
	}
}

// svcDependencies returns service dependencies (none needed on Windows; SCM handles ordering).
func svcDependencies() []string { return nil }

// ── Self-Update (Windows only, uses sc.exe) ───────────────────────────────────

func checkAndSelfUpdate(s service.Service) error {
	thisPath, err := os.Executable()
	if err != nil {
		return err
	}
	thisPath, _ = filepath.Abs(thisPath)

	out, err := exec.Command("sc", "qc", "PBPrinterService").Output()
	if err != nil {
		return nil // Service not installed
	}

	var servicePath string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "BINARY_PATH_NAME") {
			if parts := strings.SplitN(line, ":", 2); len(parts) == 2 {
				servicePath, _ = filepath.Abs(strings.Trim(strings.TrimSpace(parts[1]), `"`))
			}
			break
		}
	}
	if servicePath == "" || strings.EqualFold(thisPath, servicePath) {
		return nil
	}

	log.Printf("!!! UPDATE DETECTED !!!\n  New:       %s\n  Installed: %s", thisPath, servicePath)
	log.Println("Update service? (y + Enter to confirm, any other key to skip)")

	var resp string
	fmt.Scanln(&resp)
	if strings.ToLower(resp) != "y" {
		log.Println("Skipping update.")
		return nil
	}

	log.Println("1. Stopping service...")
	service.Control(s, "stop")
	time.Sleep(2 * time.Second)

	log.Println("2. Overwriting service file...")
	data, err := os.ReadFile(thisPath)
	if err != nil {
		return fmt.Errorf("read self: %w", err)
	}
	if err := os.WriteFile(servicePath, data, 0755); err != nil {
		log.Printf("[ERROR] Overwrite failed (try as Administrator): %v", err)
		time.Sleep(5 * time.Second)
		return err
	}

	log.Println("3. Restarting service...")
	if err := service.Control(s, "start"); err != nil {
		return fmt.Errorf("restart failed: %w", err)
	}

	log.Println("SUCCESS: Service updated. You can close this window.")
	time.Sleep(10 * time.Second)
	os.Exit(0)
	return nil
}
