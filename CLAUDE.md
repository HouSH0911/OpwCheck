# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

OpwCheck is a Go-based network monitoring system that monitors board cards (板卡), ports, and health status of network devices. It sends email alerts when issues are detected (port down, high utilization, packet errors, etc.).

## Build and Run

**Build:**
```bash
cd bin
go build -o Opwcheck_v1.6.2 opwcheck_v1.6.2.go monitorBoard_v1.6.2.go monitorPorts_v1.6.2.go configWatcher_v1.6.2.go
```

**Run:**
```bash
cd bin
./Opwcheck_v1.6.2
```

**Run with daemon script:**
```bash
cd bin
./Opw_start.sh
```

The daemon script (`Opw_start.sh`) monitors the process and automatically restarts it if it crashes. Logs are written to `log/hw_console.log` and `log/hw_error.log`.

## Configuration

Configuration is in `conf/config.json`. The application supports hot-reloading - changes to the config file are automatically detected and applied without restart.

Key configuration parameters:
- `boards`: List of devices to monitor (IP + API port + houseLocation)
  - `ip`: Device IP address
  - `apiPort`: API port number
  - `houseLocation`: Data center location identifier (e.g., "南数IDC机房")
- `portUtilizationThreshold`: Port utilization alert threshold (%)
- `utilHighThresholdCount`: Consecutive high utilization checks before alerting
- `utilalertSilencePeriod`: Alert silence period in minutes
- `utilRecoveryCount`: Consecutive normal checks before recovery alert
- `fcsPacketnumThreshold`: FCS error packet threshold
- `dropPacketnumThreshold`: Drop packet threshold
- `ppsZeroDuration`: Duration (seconds) PPS must be zero before alerting
- `ppsDropThreshold`: PPS drop threshold
- `monitorBoardInterval`: Board check interval (seconds)
- `monitorPortInterval`: Port check interval (seconds)
- `monitorHealthInterval`: Health check interval (seconds)
- `enableEmail`: Enable/disable email alerts

## Architecture

The application consists of four main components that run as concurrent goroutines:

### 1. Main Entry (`opwcheck_v1.6.2.go`)
- Initializes HTTP client with connection pooling
- Initializes SMTP connection pool for email sending
- Sets up email queue with rate limiting
- Starts config file watcher
- Launches three monitoring goroutines

### 2. Board Monitor (`monitorBoard_v1.6.2.go`)
- Monitors board card status via `/board` API endpoint
- Detects board status changes (normal ↔ abnormal)
- Sends alerts when boards go offline or change state
- Runs at `monitorBoardInterval` frequency

### 3. Port Monitor (`monitorPorts_v1.6.2.go`)
- Monitors port status via `/interface` and `/counter` API endpoints
- Tracks multiple alert conditions:
  - **Link status**: Port up/down
  - **Utilization**: High RX/TX bandwidth usage with consecutive threshold and silence period logic
  - **Error packets**: FCS error growth (RX/TX)
  - **Drop packets**: RX drop packet growth
  - **PPS zero**: Sudden drop to zero packets per second
- Uses stateful tracking with `PortDetail` to compare current vs. previous values
- Implements "difficult recovery" logic requiring consecutive normal readings before clearing alerts
- Runs at `monitorPortInterval` frequency

### 4. Health Monitor (`monitorBoard_v1.6.2.go`)
- Monitors communication between boards via `/health` API endpoint
- Detects when sub-boards lose connectivity
- Runs at `monitorHealthInterval` frequency

### 5. Config Watcher (`configWatcher_v1.6.2.go`)
- Uses `fsnotify` to watch `conf/config.json`
- Implements debouncing (500ms) to handle multiple file system events
- Reloads configuration on file changes
- Thread-safe with `sync.RWMutex`

## Alert Logic

### Utilization Alerts (v1.6.1+)
- Requires `utilHighThresholdCount` consecutive high readings before alerting
- After alerting, enters silence period (`utilalertSilencePeriod` minutes)
- Recovery requires `utilRecoveryCount` consecutive normal readings
- Prevents alert spam while ensuring genuine issues are reported

### Error/Drop Packet Alerts
- Compares current counter values with previous values
- Handles counter resets (when current < previous)
- Only alerts when increment exceeds configured threshold
- Separate tracking for RX/TX errors and RX drops

### PPS Zero Alerts (v1.6.2)
- Detects when PPS drops from above threshold to zero
- Requires sustained zero state for `ppsZeroDuration` seconds
- Only triggers if previous PPS was above `ppsDropThreshold`
- Sends recovery alert when PPS returns to non-zero

## Email System

- Uses HTML templates from `templates/` directory (severe_alert.html, warning_alert.html, success_alert.html)
- SMTP connection pool (default size: 5) for efficient email sending
- Email queue with worker pool (default: 3 workers) and rate limiting
- Rate limit controlled by `emailRateLimit` (seconds between emails)
- Can be disabled via `enableEmail` config flag

## State Management

Global state is maintained in `statuses` map (keyed by device IP):
- `BoardMonitorStatus`: Tracks alert states and port details per device
- `PortDetail`: Stores historical values for comparison (last error counts, PPS, utilization counters)
- Thread-safe access via `statusesMutex`

## Dependencies

- `gopkg.in/natefinch/lumberjack.v2`: Log rotation
- `github.com/fsnotify/fsnotify`: File system watching

## Version History

Current version: 1.6.2 (located in `bin/`)

Previous versions are archived in `bak/` directory. See README.md for detailed version history.
