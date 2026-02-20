# pb-print-sidecar

A lightweight, cross-platform print service that listens to a [PocketBase](https://pocketbase.io) instance via SSE (Server-Sent Events) and dispatches print jobs to local printers — supporting **raw label protocols (TSPL2/ZPL)** and **PDF printing**.

## Features

- Connects to PocketBase realtime API and subscribes to `print_jobs`
- Supports raw label printing: **TSPL2**, **ZPL**, **EPL**
- Supports PDF printing (Windows via SumatraPDF, Linux via CUPS `lp`)
- Parallel worker pool for high-throughput printing
- Registers itself in a `printers_registry` PocketBase collection
- Runs as a **Windows Service** or **Linux systemd service**
- Self-update support on Windows (double-click to upgrade)

## PocketBase Collections Required

### `printers_registry`
| Field | Type |
|---|---|
| `pc_id` | text |
| `printer_name` | text |
| `system_name` | text |
| `raw` | text |

### `print_jobs`
| Field | Type |
|---|---|
| `printer` | relation → `printers_registry` |
| `print_file` | file (for PDF jobs) |
| `content` | text (for raw label jobs) |
| `status` | text (`pending` / `printing` / `failed`) |

## Configuration

Copy `config.example.yaml` to `config.yaml` and edit:

```yaml
pc_id: "PC-A"
pb_url: "http://127.0.0.1:8090"
workers: 4  # parallel print workers

printers:
  "LabelPrinter":
    name: "Zebra ZT410"   # OS-level printer name
    raw: "zpl"            # "tspl2", "zpl", or empty for PDF
  "OfficeA4":
    name: "HP LaserJet"
    raw: ""               # empty = PDF mode
```

## Building

```bash
# Linux
go build -o pb-print-sidecar .

# Windows (cross-compile from Linux)
GOOS=windows GOARCH=amd64 go build -o printer_service.exe .
```

## Running

### Windows (as a service)
Double-click `printer_service.exe` — it will install and start itself as a Windows service automatically. Requires Administrator on first run.

```
printer_service.exe -service install
printer_service.exe -service start
printer_service.exe -service stop
printer_service.exe -service uninstall
printer_service.exe -service setup    # uninstall + install + start
printer_service.exe -service update   # stop for binary replacement
```

### Linux (interactive / systemd)
```bash
./pb-print-sidecar
# or install as systemd service via -service flags
```

## Windows Bundled Executables

| File | Purpose |
|---|---|
| `SumatraPDF-3.5.2-64.exe` | PDF printing on Windows |
| `PDFtoPrinter.exe` | Alternative PDF printer |
| `nssm.exe` | Alternative service manager (optional) |
| `tspl2_sample.txt` | Sample TSPL2 label for testing |
