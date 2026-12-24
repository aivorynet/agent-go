// Package transport provides WebSocket connection to AIVory backend.
package transport

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/aivorynet/agent-go/pkg/capture"
)

// Version is the version of the agent.
const Version = "1.1.0"

const maxPending = 100

// Connection represents a WebSocket connection to the AIVory backend.
type Connection struct {
	url       string
	apiKey    string
	agentID   string
	environment string
	debug     bool
	conn      *websocket.Conn
	connected bool
	authenticated bool
	mu        sync.RWMutex

	reconnectAttempts int
	reconnectDelay    time.Duration

	// Messages that wait for the connection, oldest first.
	pending   [][]byte
	pendingMu sync.Mutex
	wake      chan struct{}
	done      chan struct{}
	stopOnce  sync.Once

	breakpointCallback func(string, interface{})
}

// Message represents a WebSocket message.
type Message struct {
	Type      string      `json:"type"`
	Payload   interface{} `json:"payload"`
	Timestamp int64       `json:"timestamp"`
}

// NewConnection creates a new connection.
func NewConnection(url, apiKey, agentID, environment string, debug bool) *Connection {
	return &Connection{
		url:                  url,
		apiKey:               apiKey,
		agentID:              agentID,
		environment:          environment,
		debug:                debug,
		reconnectDelay:       time.Second,
		wake:                 make(chan struct{}, 1),
		done:                 make(chan struct{}),
	}
}

// Connect establishes the WebSocket connection.
func (c *Connection) Connect(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.done:
			return
		default:
		}

		err := c.connect()
		if err != nil {
			if c.debug {
				log.Printf("[AIVory Monitor] Connection error: %v", err)
			}

			// No limit: an agent that gives up during an outage stays silent until the next restart.
			c.reconnectAttempts++
			delay := c.reconnectDelay * time.Duration(1<<uint(min(c.reconnectAttempts-1, 6)))
			if delay > 60*time.Second {
				delay = 60 * time.Second
			}

			if c.debug {
				log.Printf("[AIVory Monitor] Reconnecting in %v (attempt %d)", delay, c.reconnectAttempts)
			}

			if !c.sleep(ctx, delay) {
				return
			}
			continue
		}

		registered := c.runMessageLoop()
		if registered {
			c.reconnectAttempts = 0
		} else {
			c.reconnectAttempts++
		}
		if !c.sleep(ctx, c.reconnectDelay*time.Duration(1<<uint(min(c.reconnectAttempts, 6)))) {
			return
		}
	}
}

// sleep waits, and returns false when the agent stops first.
func (c *Connection) sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-c.done:
		return false
	case <-time.After(d):
		return true
	}
}

// Flush waits until each queued message is sent. It returns false when the time is over first.
func (c *Connection) Flush(timeout time.Duration) bool {
	end := time.Now().Add(timeout)
	for {
		c.pendingMu.Lock()
		empty := len(c.pending) == 0
		c.pendingMu.Unlock()
		if empty {
			return true
		}
		select {
		case <-c.done:
			return false
		case <-time.After(10 * time.Millisecond):
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// Disconnect closes the connection.
func (c *Connection) Disconnect() {
	c.stopOnce.Do(func() { close(c.done) })

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}

	c.connected = false
	c.authenticated = false
}

// SendException sends an exception capture to the backend.
func (c *Connection) SendException(exc *capture.ExceptionCapture) {
	c.send("exception", exc)
}

// SendBreakpointHit sends a breakpoint hit to the backend.
func (c *Connection) SendBreakpointHit(breakpointID string, payload map[string]interface{}) {
	payload["breakpoint_id"] = breakpointID
	payload["agent_id"] = c.agentID
	c.send("breakpoint_hit", payload)
}

// SetBreakpointCallback registers a callback for breakpoint commands.
func (c *Connection) SetBreakpointCallback(callback func(string, interface{})) {
	c.breakpointCallback = callback
}

// IsConnected returns true if connected and authenticated.
func (c *Connection) IsConnected() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.connected && c.authenticated
}

func (c *Connection) connect() error {
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+c.apiKey)

	if c.debug {
		log.Printf("[AIVory Monitor] Connecting to %s", c.url)
	}

	conn, _, err := websocket.DefaultDialer.Dial(c.url, headers)
	if err != nil {
		return err
	}

	c.mu.Lock()
	c.conn = conn
	c.connected = true
	c.mu.Unlock()

	if c.debug {
		log.Println("[AIVory Monitor] WebSocket connected")
	}

	// Authenticate
	c.authenticate()

	return nil
}

func (c *Connection) authenticate() {
	hostname, _ := os.Hostname()

	payload := map[string]interface{}{
		"api_key":       c.apiKey,
		"agent_version": Version,
		"hostname":      hostname,
		"runtime":       "go",
		"agent_id":      c.agentID,
		"environment":   c.environment,
	}

	c.sendDirect("register", payload)
}

// runMessageLoop returns when the connection ends. The result is true when the backend accepted the agent.
func (c *Connection) runMessageLoop() (registered bool) {
	c.mu.RLock()
	conn := c.conn
	c.mu.RUnlock()
	if conn == nil {
		return false
	}
	defer conn.Close()

	// Start heartbeat
	heartbeatTicker := time.NewTicker(30 * time.Second)
	defer heartbeatTicker.Stop()

	// Read messages
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			_, message, err := conn.ReadMessage()
			if err != nil {
				if c.debug && !websocket.IsCloseError(err, websocket.CloseNormalClosure) {
					log.Printf("[AIVory Monitor] Read error: %v", err)
				}
				return
			}
			c.handleMessage(message)
		}
	}()

	// Main loop
	for {
		select {
		case <-c.done:
			return
		case <-readDone:
			c.mu.Lock()
			c.connected = false
			c.authenticated = false
			c.mu.Unlock()
			return
		case <-heartbeatTicker.C:
			if c.IsConnected() {
				c.send("heartbeat", map[string]interface{}{
					"timestamp": time.Now().UnixMilli(),
				})
			}
		case <-c.wake:
			if !c.IsConnected() {
				continue // handleRegistered wakes this loop again
			}
			registered = true
			if err := c.writePending(conn); err != nil {
				if c.debug {
					log.Printf("[AIVory Monitor] Write error: %v", err)
				}
				c.mu.Lock()
				c.connected = false
				c.authenticated = false
				c.mu.Unlock()
				return
			}
		}
	}
}

// writePending sends the queue. A message leaves the queue only after it was sent.
func (c *Connection) writePending(conn *websocket.Conn) error {
	for {
		c.pendingMu.Lock()
		if len(c.pending) == 0 {
			c.pendingMu.Unlock()
			return nil
		}
		msg := c.pending[0]
		c.pendingMu.Unlock()

		conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if err := conn.WriteMessage(websocket.TextMessage, msg); err != nil {
			return err
		}

		c.pendingMu.Lock()
		if len(c.pending) > 0 && &c.pending[0][0] == &msg[0] {
			c.pending = c.pending[1:]
		}
		c.pendingMu.Unlock()
	}
}

func (c *Connection) wakeSender() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *Connection) handleMessage(data []byte) {
	var msg Message
	if err := json.Unmarshal(data, &msg); err != nil {
		if c.debug {
			log.Printf("[AIVory Monitor] Error parsing message: %v", err)
		}
		return
	}

	if c.debug {
		log.Printf("[AIVory Monitor] Received: %s", msg.Type)
	}

	switch msg.Type {
	case "registered":
		c.handleRegistered()
	case "error":
		c.handleError(msg.Payload)
	case "heartbeat_ack":
	case "set_breakpoint":
		if c.breakpointCallback != nil {
			c.breakpointCallback("set", msg.Payload)
		}
	case "remove_breakpoint":
		if c.breakpointCallback != nil {
			c.breakpointCallback("remove", msg.Payload)
		}
	default:
		if c.debug {
			log.Printf("[AIVory Monitor] Unhandled message type: %s", msg.Type)
		}
	}
}

func (c *Connection) handleRegistered() {
	c.mu.Lock()
	c.authenticated = true
	c.mu.Unlock()
	c.wakeSender()

	if c.debug {
		log.Println("[AIVory Monitor] Agent registered")
	}
}

func (c *Connection) handleError(payload interface{}) {
	payloadMap, ok := payload.(map[string]interface{})
	if !ok {
		return
	}

	code, _ := payloadMap["code"].(string)
	message, _ := payloadMap["message"].(string)

	log.Printf("[AIVory Monitor] Backend error: %s - %s", code, message)

	if code == "auth_error" || code == "invalid_api_key" {
		log.Println("[AIVory Monitor] Authentication failed, disabling reconnect")
		c.Disconnect()
	}
}

func (c *Connection) send(msgType string, payload interface{}) {
	msg := Message{
		Type:      msgType,
		Payload:   payload,
		Timestamp: time.Now().UnixMilli(),
	}

	data, err := json.Marshal(msg)
	if err != nil {
		if c.debug {
			log.Printf("[AIVory Monitor] Error marshaling message: %v", err)
		}
		return
	}

	c.pendingMu.Lock()
	if len(c.pending) >= maxPending {
		c.pending = c.pending[1:] // the oldest message goes
	}
	c.pending = append(c.pending, data)
	c.pendingMu.Unlock()
	c.wakeSender()
}

func (c *Connection) sendDirect(msgType string, payload interface{}) {
	msg := Message{
		Type:      msgType,
		Payload:   payload,
		Timestamp: time.Now().UnixMilli(),
	}

	data, err := json.Marshal(msg)
	if err != nil {
		return
	}

	c.mu.RLock()
	conn := c.conn
	c.mu.RUnlock()

	if conn != nil {
		conn.WriteMessage(websocket.TextMessage, data)
	}
}
