# Changelog

All notable changes to the AIVory Monitor Go Agent will be documented in this file.

This project adheres to [Semantic Versioning](https://semver.org/).

## [1.1.0] - 2026-12-23

### Added
- The agent removes passwords, tokens, keys and cookies before data leaves the process
- `Flush(timeout)` waits until each captured error is sent

### Fixed
- Errors go into a queue. An error before the connection or during an outage is not lost
- The agent has no limit for reconnects
- The agent does not handle signals. Your application decides what SIGTERM does

## [0.1.2] - 2026-04-02

### Fixed
- Updated default WebSocket endpoint from `/monitor/agent` to `/ws/agent`
- Added missing `agent_id` to breakpoint_hit payload

## [0.1.1] - 2026-02-27

### Changed
- Updated WebSocket endpoint to `wss://api.aivory.net/monitor/agent`

## [0.1.0] - 2026-02-16

### Added
- Panic recovery via defer/recover pattern
- Manual error capture with optional context
- Goroutine-safe agent with sync.RWMutex
- Functional options configuration pattern
- WebSocket transport via gorilla/websocket
- SIGINT/SIGTERM signal handling for graceful shutdown
- User and custom context enrichment
- Configurable sampling rate and capture depth
- Environment variable and programmatic configuration
