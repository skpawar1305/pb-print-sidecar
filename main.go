package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kardianos/service"
	"gopkg.in/yaml.v3"
)

// ── Config & Types ────────────────────────────────────────────────────────────

type PrinterConfig struct {
	Name string `yaml:"name"`
	Raw  string `yaml:"raw"` // "tspl2", "zpl", "epl", or empty for PDF
}

type Config struct {
	PCID     string                   `yaml:"pc_id"`
	PBUrl    string                   `yaml:"pb_url"`
	Workers  int                      `yaml:"workers"` // parallel print workers (default 4)
	Printers map[string]PrinterConfig `yaml:"printers"`
}

type PrinterRegistry struct {
	ID          string `json:"id,omitempty"`
	PCID        string `json:"pc_id"`
	PrinterName string `json:"printer_name"`
	SystemName  string `json:"system_name"`
	Raw         string `json:"raw"`
}

type PrintJob struct {
	ID        string `json:"id"`
	Printer   string `json:"printer"`
	PrintFile string `json:"print_file"`
	Content   string `json:"content"`
	Status    string `json:"status"`
}

type SSEEvent struct {
	Action string          `json:"action"`
	Record json.RawMessage `json:"record"`
}

// ── Service Structure ─────────────────────────────────────────────────────────

type program struct {
	jobs chan PrintJob
	cfg  *Config
	wg   sync.WaitGroup
}

func (p *program) Start(s service.Service) error {
	go p.run()
	return nil
}

func (p *program) Stop(s service.Service) error {
	log.Println("Stopping service — draining job queue...")
	close(p.jobs)
	p.wg.Wait()
	log.Println("Service stopped cleanly.")
	return nil
}

func (p *program) run() {
	ex, err := os.Executable()
	if err != nil {
		log.Fatalf("Failed to find executable path: %v", err)
	}
	exPath := filepath.Dir(ex)
	if err := os.Chdir(exPath); err != nil {
		log.Printf("Warning: chdir to %s failed: %v", exPath, err)
	}

	log.SetFlags(log.LstdFlags | log.Lshortfile)
	log.Printf("Printer Service starting in %s", exPath)

	cfg, err := loadConfig("config.yaml")
	if err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}
	p.cfg = cfg

	workers := cfg.Workers
	if workers <= 0 {
		workers = 4
	}

	// Job channel — buffered so SSE reader never blocks on a slow printer
	p.jobs = make(chan PrintJob, workers*4)

	log.Printf("PC ID: %s | PocketBase: %s | Printers: %d | Workers: %d",
		cfg.PCID, cfg.PBUrl, len(cfg.Printers), workers)

	if err := registerPrinters(cfg); err != nil {
		log.Printf("Warning: printer registration error: %v", err)
	}

	// Spin up worker pool
	for i := 0; i < workers; i++ {
		p.wg.Add(1)
		go func(id int) {
			defer p.wg.Done()
			log.Printf("Worker %d ready", id)
			for job := range p.jobs {
				if err := processPrintJob(&job, cfg); err != nil {
					log.Printf("Worker %d: job %s error: %v", id, job.ID, err)
				}
			}
			log.Printf("Worker %d exiting", id)
		}(i)
	}

	log.Println("Starting SSE listener...")
	if err := listenSSE(cfg, p.jobs); err != nil {
		log.Fatalf("SSE listener failed: %v", err)
	}
}

// ── Main ──────────────────────────────────────────────────────────────────────

func main() {
	svcConfig := &service.Config{
		Name:         "PBPrinterService",
		DisplayName:  "PocketBase Printer Service",
		Description:  "Manages local printing for PocketBase (TSPL/ZPL/PDF)",
		Option:       svcOptions(),
		Dependencies: svcDependencies(),
	}

	prg := &program{}
	s, err := service.New(prg, svcConfig)
	if err != nil {
		log.Fatal(err)
	}

	serviceFlag := flag.String("service", "", "Control the system service: install, uninstall, start, stop, setup, update")
	flag.Parse()

	if *serviceFlag != "" {
		switch *serviceFlag {
		case "setup":
			log.Println("Installing service...")
			// Uninstall first to ensure current settings (StartType, DelayedAutoStart) are applied.
			if err := service.Control(s, "uninstall"); err != nil {
				log.Printf("Uninstall note (may not exist yet): %v", err)
			}
			if err := service.Control(s, "install"); err != nil {
				log.Fatalf("Install failed: %v", err)
			}
			log.Println("Starting service...")
			if err := service.Control(s, "start"); err != nil {
				log.Fatalf("Start failed: %v", err)
			}
			log.Println("Service setup complete!")

		case "update":
			log.Println("Stopping service for update...")
			if err := service.Control(s, "stop"); err != nil {
				log.Printf("Stop note: %v", err)
			}
			log.Println("Service stopped. Replace printer-worker.exe then double-click to restart.")
			log.Println("Press Enter to exit...")
			fmt.Scanln()

		default:
			if err := service.Control(s, *serviceFlag); err != nil {
				log.Printf("Valid actions: %q\n", service.ControlAction)
				log.Fatal(err)
			}
		}
		return
	}

	if !service.Interactive() {
		if err := s.Run(); err != nil {
			if logger, _ := s.Logger(nil); logger != nil {
				logger.Error(err)
			}
		}
		return
	}

	// Interactive / double-click path
	log.Println("Running in Interactive Mode.")

	if err := checkAndSelfUpdate(s); err != nil {
		log.Printf("Self-update check (non-fatal): %v", err)
	}

	log.Println("Ensuring service is installed/started...")
	// Reinstall to apply current settings (uninstall is harmless if not yet installed).
	_ = service.Control(s, "uninstall")
	if err := service.Control(s, "install"); err != nil {
		log.Printf("Install failed: %v", err)
	} else {
		log.Println("Service installed.")
	}

	if err := service.Control(s, "start"); err == nil {
		log.Println("SUCCESS: Service started in background. You can close this window.")
		time.Sleep(5 * time.Second)
		return
	} else {
		log.Printf("Could not start as service (need Admin?): %v", err)
		log.Println("Falling back to console mode — keep this window open.")
	}

	if err := s.Run(); err != nil {
		log.Fatal(err)
	}
}

// ── File / Print Helpers ──────────────────────────────────────────────────────

func loadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	return &cfg, nil
}

// ── Printer Registration ──────────────────────────────────────────────────────

func registerPrinters(cfg *Config) error {
	log.Println("Registering printers with PocketBase...")
	var errs []string

	for nickname, printerCfg := range cfg.Printers {
		if err := registerPrinter(cfg, nickname, printerCfg); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", nickname, err))
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("registration errors: %s", strings.Join(errs, "; "))
	}
	return nil
}

func registerPrinter(cfg *Config, nickname string, printerCfg PrinterConfig) error {
	filter := fmt.Sprintf("pc_id='%s' && printer_name='%s'", cfg.PCID, nickname)
	listURL := fmt.Sprintf("%s/api/collections/printers_registry/records?filter=%s",
		cfg.PBUrl, url.QueryEscape(filter))

	resp, err := http.Get(listURL)
	if err != nil {
		return fmt.Errorf("check request: %w", err)
	}
	defer resp.Body.Close()

	var listResult struct {
		TotalItems int               `json:"totalItems"`
		Items      []PrinterRegistry `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&listResult); err != nil {
		return fmt.Errorf("decode list response: %w", err)
	}

	registry := PrinterRegistry{
		PCID:        cfg.PCID,
		PrinterName: nickname,
		SystemName:  printerCfg.Name,
		Raw:         printerCfg.Raw,
	}
	body, err := json.Marshal(registry)
	if err != nil {
		return fmt.Errorf("marshal registry: %w", err)
	}

	if listResult.TotalItems > 0 && len(listResult.Items) > 0 {
		existing := listResult.Items[0]
		if existing.SystemName == printerCfg.Name && existing.Raw == printerCfg.Raw {
			log.Printf("  ✓ %s (no change)", nickname)
			return nil
		}
		log.Printf("  ↻ Updating %s (ID: %s)...", nickname, existing.ID)
		updateURL := fmt.Sprintf("%s/api/collections/printers_registry/records/%s", cfg.PBUrl, existing.ID)
		req, _ := http.NewRequest("PATCH", updateURL, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		pResp, err := http.DefaultClient.Do(req)
		if err != nil {
			return fmt.Errorf("patch: %w", err)
		}
		pResp.Body.Close()
	} else {
		log.Printf("  + Creating %s...", nickname)
		createURL := fmt.Sprintf("%s/api/collections/printers_registry/records", cfg.PBUrl)
		cResp, err := http.Post(createURL, "application/json", bytes.NewReader(body))
		if err != nil {
			return fmt.Errorf("create: %w", err)
		}
		cResp.Body.Close()
	}
	return nil
}

// ── SSE Listener ──────────────────────────────────────────────────────────────

func listenSSE(cfg *Config, jobs chan<- PrintJob) error {
	sseURL := fmt.Sprintf("%s/api/realtime", cfg.PBUrl)

	for {
		log.Printf("Connecting to SSE: %s", sseURL)

		req, err := http.NewRequest("GET", sseURL, nil)
		if err != nil {
			return fmt.Errorf("create request: %w", err)
		}
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Cache-Control", "no-cache")

		client := &http.Client{Timeout: 0}
		resp, err := client.Do(req)
		if err != nil {
			log.Printf("SSE connection error: %v — retrying in 5s", err)
			time.Sleep(5 * time.Second)
			continue
		}

		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			log.Printf("SSE unexpected status %d — retrying in 5s", resp.StatusCode)
			time.Sleep(5 * time.Second)
			continue
		}

		log.Println("SSE connected")
		err = processSSEStream(resp.Body, cfg, jobs)
		resp.Body.Close()
		if err != nil {
			log.Printf("SSE stream error: %v — reconnecting in 5s", err)
		}
		time.Sleep(5 * time.Second)
	}
}

// processSSEStream uses a bufio.Scanner to correctly handle line boundaries,
// avoiding the chunk-split bug in the original raw-read approach.
func processSSEStream(body io.ReadCloser, cfg *Config, jobs chan<- PrintJob) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), 64*1024) // 64 KB per line max

	var eventType string
	var dataLines []string

	for scanner.Scan() {
		line := scanner.Text()

		switch {
		case strings.HasPrefix(line, "event:"):
			eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))

		case strings.HasPrefix(line, "data:"):
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))

		case line == "":
			if len(dataLines) == 0 {
				continue
			}
			data := strings.Join(dataLines, "\n")

			if eventType == "PB_CONNECT" {
				if err := handleConnect(data, cfg, jobs); err != nil {
					log.Printf("handleConnect error: %v", err)
				}
			} else {
				dispatchSSEEvent(eventType, data, cfg, jobs)
			}

			// Reset for next event
			dataLines = dataLines[:0]
			eventType = ""
		}
	}

	if err := scanner.Err(); err != nil {
		return fmt.Errorf("scanner: %w", err)
	}
	return io.EOF
}

func handleConnect(data string, cfg *Config, jobs chan<- PrintJob) error {
	var msg struct {
		ClientID string `json:"clientId"`
	}
	if err := json.Unmarshal([]byte(data), &msg); err != nil {
		return fmt.Errorf("unmarshal connect: %w", err)
	}
	log.Printf("SSE ClientID: %s — subscribing to print_jobs", msg.ClientID)

	subBody, err := json.Marshal(map[string]interface{}{
		"clientId":      msg.ClientID,
		"subscriptions": []string{"print_jobs"},
	})
	if err != nil {
		return fmt.Errorf("marshal sub: %w", err)
	}

	subURL := fmt.Sprintf("%s/api/realtime", cfg.PBUrl)
	resp, err := http.Post(subURL, "application/json", bytes.NewReader(subBody))
	if err != nil {
		return fmt.Errorf("subscribe: %w", err)
	}
	resp.Body.Close()
	go fetchAndQueuePendingJobs(cfg, jobs)
	return nil
}

func fetchAndQueuePendingJobs(cfg *Config, jobs chan<- PrintJob) {
	log.Println("Fetching pending print jobs...")
	u := fmt.Sprintf("%s/api/collections/print_jobs/records?filter=%s&perPage=200",
		cfg.PBUrl, url.QueryEscape("status='pending'"))
	resp, err := http.Get(u)
	if err != nil {
		log.Printf("fetchPendingJobs: %v", err)
		return
	}
	defer resp.Body.Close()

	var result struct {
		Items []PrintJob `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		log.Printf("fetchPendingJobs decode: %v", err)
		return
	}

	for _, job := range result.Items {
		printerReg, err := fetchPrinterDetails(job.Printer, cfg)
		if err != nil {
			log.Printf("fetchPendingJobs: fetchPrinterDetails for job %s: %v", job.ID, err)
			continue
		}
		if printerReg.PCID != cfg.PCID {
			continue
		}
		job.Printer = printerReg.PrinterName
		log.Printf("Queuing pending job %s → %s", job.ID, job.Printer)
		select {
		case jobs <- job:
		default:
			log.Printf("WARNING: job queue full — dropping pending job %s", job.ID)
			updateJobStatus(job.ID, "failed", cfg)
		}
	}
}

func dispatchSSEEvent(eventType, data string, cfg *Config, jobs chan<- PrintJob) {
	var event SSEEvent
	if err := json.Unmarshal([]byte(data), &event); err != nil || event.Action != "create" {
		return
	}

	var job PrintJob
	if err := json.Unmarshal(event.Record, &job); err != nil {
		log.Printf("Unmarshal job error: %v", err)
		return
	}

	// Confirm this job belongs to our PC before queuing
	printerReg, err := fetchPrinterDetails(job.Printer, cfg)
	if err != nil {
		log.Printf("fetchPrinterDetails error for job %s: %v", job.ID, err)
		return
	}
	if printerReg.PCID != cfg.PCID {
		return // Not ours
	}

	log.Printf("Queuing job %s → %s", job.ID, printerReg.PrinterName)
	// Attach resolved system name so workers don't need to fetch it again
	job.Printer = printerReg.PrinterName

	select {
	case jobs <- job:
	default:
		log.Printf("WARNING: job queue full — dropping job %s", job.ID)
		updateJobStatus(job.ID, "failed", cfg)
	}
}

// ── Job Processing ────────────────────────────────────────────────────────────

func processPrintJob(job *PrintJob, cfg *Config) error {
	updateJobStatus(job.ID, "printing", cfg)

	printerCfg, ok := cfg.Printers[job.Printer]
	if !ok {
		updateJobStatus(job.ID, "failed", cfg)
		return fmt.Errorf("unknown printer nickname: %s", job.Printer)
	}

	var printErr error

	if printerCfg.Raw != "" {
		if job.Content == "" {
			updateJobStatus(job.ID, "failed", cfg)
			return fmt.Errorf("job %s: empty content for raw print", job.ID)
		}
		// Normalise line endings to CR+LF as required by label protocols
		content := strings.ReplaceAll(job.Content, "\r\n", "\n")
		content = strings.ReplaceAll(content, "\n", "\r\n")
		if !strings.HasSuffix(content, "\r\n") {
			content += "\r\n"
		}
		printErr = printRaw([]byte(content), printerCfg.Name)
	} else {
		fileURL := fmt.Sprintf("%s/api/files/print_jobs/%s/%s", cfg.PBUrl, job.ID, job.PrintFile)
		pdfPath, err := downloadFile(fileURL, ".pdf")
		if err != nil {
			updateJobStatus(job.ID, "failed", cfg)
			return fmt.Errorf("download pdf: %w", err)
		}
		defer os.Remove(pdfPath)
		printErr = printPDF(pdfPath, printerCfg.Name)
	}

	if printErr != nil {
		updateJobStatus(job.ID, "failed", cfg)
		return fmt.Errorf("print: %w", printErr)
	}

	log.Printf("Job %s printed OK — deleting record", job.ID)
	return deleteJob(job.ID, cfg)
}

// ── PocketBase Helpers ────────────────────────────────────────────────────────

func fetchPrinterDetails(printerID string, cfg *Config) (*PrinterRegistry, error) {
	u := fmt.Sprintf("%s/api/collections/printers_registry/records/%s", cfg.PBUrl, printerID)
	resp, err := http.Get(u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var reg PrinterRegistry
	if err := json.NewDecoder(resp.Body).Decode(&reg); err != nil {
		return nil, err
	}
	return &reg, nil
}

func updateJobStatus(jobID, status string, cfg *Config) {
	u := fmt.Sprintf("%s/api/collections/print_jobs/records/%s", cfg.PBUrl, jobID)
	body, _ := json.Marshal(map[string]string{"status": status})
	req, _ := http.NewRequest("PATCH", u, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Printf("updateJobStatus %s→%s error: %v", jobID, status, err)
		return
	}
	resp.Body.Close()
}

func deleteJob(jobID string, cfg *Config) error {
	u := fmt.Sprintf("%s/api/collections/print_jobs/records/%s", cfg.PBUrl, jobID)
	req, _ := http.NewRequest("DELETE", u, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("deleteJob %s: %w", jobID, err)
	}
	resp.Body.Close()
	return nil
}

// ── File / Print Helpers ──────────────────────────────────────────────────────

// downloadFile fetches a URL and saves it to a temp file with the given extension.
// The dead-code `baseUrl` parameter from the original has been removed.
func downloadFile(fileURL, extension string) (string, error) {
	resp, err := http.Get(fileURL)
	if err != nil {
		return "", fmt.Errorf("http get: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected status %d for %s", resp.StatusCode, fileURL)
	}

	tmp, err := os.CreateTemp("", "printjob-*"+extension)
	if err != nil {
		return "", fmt.Errorf("create temp: %w", err)
	}
	defer tmp.Close()

	if _, err := io.Copy(tmp, resp.Body); err != nil {
		os.Remove(tmp.Name())
		return "", fmt.Errorf("write temp: %w", err)
	}
	return tmp.Name(), nil
}

// base64 import kept for reference; no longer used (raw bytes go directly to the printer)
var _ = base64.StdEncoding
