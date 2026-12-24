package agent

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// hub is a small backend that keeps the exceptions.
type hub struct {
	*httptest.Server
	mu     sync.Mutex
	errors []map[string]interface{}
	conns  []*websocket.Conn
}

func newHub(delay time.Duration) *hub {
	h := &hub{}
	up := websocket.Upgrader{}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		h.mu.Lock()
		h.conns = append(h.conns, c)
		h.mu.Unlock()
		for {
			var m struct {
				Type    string                 `json:"type"`
				Payload map[string]interface{} `json:"payload"`
			}
			if c.ReadJSON(&m) != nil {
				return
			}
			switch m.Type {
			case "register":
				c.WriteJSON(map[string]interface{}{"type": "registered", "payload": map[string]string{}})
			case "exception":
				h.mu.Lock()
				h.errors = append(h.errors, m.Payload)
				h.mu.Unlock()
			}
		}
	}))
	return h
}

func (h *hub) messages(want int) []string {
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		h.mu.Lock()
		n := len(h.errors)
		h.mu.Unlock()
		if n >= want {
			break
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, e := range h.errors {
		out = append(out, e["message"].(string))
	}
	return out
}

func start(h *hub) *Agent {
	a := &Agent{
		config:        NewConfig(WithAPIKey("k"), WithBackendURL("ws"+strings.TrimPrefix(h.URL, "http"))),
		customContext: map[string]interface{}{}, user: map[string]string{},
	}
	a.Start()
	return a
}

func explode() { panic("early crash") }

func TestPanicBeforeTheConnectionArrives(t *testing.T) {
	h := newHub(200 * time.Millisecond)
	defer h.Close()
	a := start(h)
	func() {
		defer func() { recover() }()
		defer a.CapturePanic()
		explode()
	}()
	if got := h.messages(1); len(got) != 1 || got[0] != "early crash" {
		t.Fatalf("got %v", got)
	}
	frame := h.errors[0]["stack_trace"].([]interface{})[0].(map[string]interface{})
	if !strings.HasSuffix(frame["method_name"].(string), "explode") {
		t.Fatalf("the first frame must be the place of the panic, got %v", frame)
	}
}

func TestErrorDuringAnOutageArrivesLater(t *testing.T) {
	h := newHub(0)
	defer h.Close()
	a := start(h)
	a.CaptureError(errors.New("one"))
	h.messages(1)
	h.mu.Lock()
	h.conns[0].Close()
	h.mu.Unlock()
	time.Sleep(100 * time.Millisecond)
	a.CaptureError(errors.New("two"))
	if got := h.messages(2); len(got) != 2 || got[1] != "two" {
		t.Fatalf("got %v", got)
	}
}

func TestSecretsStayInTheProcess(t *testing.T) {
	h := newHub(0)
	defer h.Close()
	a := start(h)
	ctx := map[string]interface{}{"password": "hunter2", "nested": map[string]string{"api_key": "hunter2"}, "shop": "berlin", "bad": make(chan int)}
	a.CaptureError(errors.New("connect postgres://u:hunter2@db/x"), ctx)
	h.messages(1)
	raw, _ := json.Marshal(h.errors)
	if strings.Contains(string(raw), "hunter2") || !strings.Contains(string(raw), "berlin") {
		t.Fatalf("got %s", raw)
	}
	if ctx["password"] != "hunter2" {
		t.Fatal("the agent changed the data of the program")
	}
}

func TestStopTwiceAndFlushWithoutBackend(t *testing.T) {
	h := newHub(0)
	h.Close()
	a := start(h)
	a.CaptureError(errors.New("x"))
	if a.Flush(50 * time.Millisecond) {
		t.Fatal("nothing was sent")
	}
	a.connection.Disconnect()
	a.connection.Disconnect()
}
