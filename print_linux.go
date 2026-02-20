//go:build linux

package main

import (
	"bytes"
	"fmt"
	"os/exec"

	"github.com/kardianos/service"
)

// printRaw sends raw label data (TSPL2/ZPL) to a CUPS printer via `lp -o raw`.
func printRaw(data []byte, printerName string) error {
	cmd := exec.Command("lp", "-d", printerName, "-o", "raw", "-")
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("lp raw: %w (output: %s)", err, bytes.TrimSpace(out))
	}
	return nil
}

// printPDF sends a PDF file to a CUPS printer.
func printPDF(pdfPath, printerName string) error {
	out, err := exec.Command("lp", "-d", printerName, pdfPath).CombinedOutput()
	if err != nil {
		return fmt.Errorf("lp pdf: %w (output: %s)", err, bytes.TrimSpace(out))
	}
	return nil
}

// svcOptions returns Linux systemd service options (plain automatic start).
func svcOptions() service.KeyValue {
	return service.KeyValue{
		"StartType": "automatic",
	}
}

// svcDependencies ensures the service starts after the network is ready,
// equivalent to Windows' DelayedAutoStart.
func svcDependencies() []string {
	return []string{"After=network-online.target", "Wants=network-online.target"}
}

// checkAndSelfUpdate is a no-op on Linux; use your package manager or systemd to update.
func checkAndSelfUpdate(s service.Service) error {
	return nil
}
