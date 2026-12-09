package playback

import (
	"errors"
	"sync"
	"time"
)

// ErrRealtimeConnectionNotFound is returned when a session has no active realtime connection.
var ErrRealtimeConnectionNotFound = errors.New("realtime connection not found")

// RealtimeConnection is the minimal send interface required by the hub.
// Implementations must ensure WriteJSON is bounded by an external deadline or
// cancellation policy; the hub serializes writes per session and assumes each
// write returns in finite time.
type RealtimeConnection interface {
	WriteJSON(v any) error
}

type sessionLane struct {
	conn       RealtimeConnection
	mu         sync.Mutex
	closed     bool
	generation uint64
	// connectedAt is when the current connection took the lane. Replicas
	// compare it to decide which holds the newest connection.
	connectedAt time.Time
}

// RealtimeRegistration is an opaque ownership token for a realtime connection.
type RealtimeRegistration struct {
	sessionID  string
	lane       *sessionLane
	generation uint64
}

// RealtimeHub stores one active realtime connection per playback session.
type RealtimeHub struct {
	mu                   sync.RWMutex
	connections          map[string]*sessionLane
	onInitialRegister    func()
	onRegisterLaneLookup func(sessionID string, lane *sessionLane)

	// laneObserver, when set, learns that a session's lane was opened (or
	// taken over by a new connection) and that it closed. It runs after the
	// hub's locks are released and must not block.
	laneObserver func(sessionID string, open bool)

	// held keeps the one message per session that SendWhenConnected could not
	// send yet, until the session's lane opens or the message expires.
	held map[string]heldMessage
	// heldEpoch counts holds and clears, so a send that lost its lane puts its
	// message back only when nothing replaced or cleared it meanwhile.
	heldEpoch uint64
}

// heldMessage is a message waiting for its session's lane.
type heldMessage struct {
	message any
	expires time.Time
}

// maxHeldMessages bounds the messages held for sessions whose player has not
// connected; past it, expired ones are dropped first and then the new one is.
const maxHeldMessages = 4096

// NewRealtimeHub creates an empty realtime hub.
func NewRealtimeHub() *RealtimeHub {
	return &RealtimeHub{
		connections: make(map[string]*sessionLane),
	}
}

// Register associates a realtime connection with a playback session.
// A later registration for the same session replaces the prior connection.
func (h *RealtimeHub) Register(sessionID string, conn RealtimeConnection) *RealtimeRegistration {
	if h == nil || sessionID == "" || conn == nil {
		return nil
	}

	h.mu.Lock()
	lane := h.connections[sessionID]
	if lane == nil {
		lane = &sessionLane{conn: conn, generation: 1, connectedAt: time.Now()}
		h.connections[sessionID] = lane
		observer := h.laneObserver
		h.mu.Unlock()
		if h.onInitialRegister != nil {
			h.onInitialRegister()
		}
		if observer != nil {
			observer(sessionID, true)
		}
		h.sendHeld(sessionID)
		return &RealtimeRegistration{sessionID: sessionID, lane: lane, generation: 1}
	}
	observer := h.laneObserver
	h.mu.Unlock()

	if h.onRegisterLaneLookup != nil {
		h.onRegisterLaneLookup(sessionID, lane)
	}
	lane.mu.Lock()
	if lane.closed {
		lane.mu.Unlock()
		return nil
	}
	lane.conn = conn
	lane.closed = false
	lane.generation++
	lane.connectedAt = time.Now()
	reg := &RealtimeRegistration{
		sessionID:  sessionID,
		lane:       lane,
		generation: lane.generation,
	}
	lane.mu.Unlock()
	if observer != nil {
		observer(sessionID, true)
	}
	h.sendHeld(sessionID)

	return reg
}

// SendWhenConnected sends message to the session's player now when its lane
// is open, and otherwise holds it until the lane opens, for at most ttl. A
// start decides its plan before the player opens its socket, so a notice about
// that plan would otherwise be lost. Each session holds one message: a newer
// one replaces it. sent reports whether the message went out now.
func (h *RealtimeHub) SendWhenConnected(sessionID string, message any, ttl time.Duration) (sent bool, err error) {
	if h == nil || sessionID == "" || ttl <= 0 {
		return false, ErrRealtimeConnectionNotFound
	}
	err = h.Send(sessionID, message)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, ErrRealtimeConnectionNotFound) {
		return false, err
	}
	now := time.Now()
	h.mu.Lock()
	if h.held == nil {
		h.held = make(map[string]heldMessage)
	}
	if _, replacing := h.held[sessionID]; !replacing && len(h.held) >= maxHeldMessages {
		for id, held := range h.held {
			if !now.Before(held.expires) {
				delete(h.held, id)
			}
		}
		if len(h.held) >= maxHeldMessages {
			h.mu.Unlock()
			return false, ErrRealtimeConnectionNotFound
		}
	}
	h.held[sessionID] = heldMessage{message: message, expires: now.Add(ttl)}
	h.heldEpoch++
	h.mu.Unlock()
	// The lane may have opened between the failed send and the hold.
	h.sendHeld(sessionID)
	return false, nil
}

// ClearHeld forgets the message held for sessionID, if any: what it said is
// no longer true, as when a replan moved playback to another version before
// the player connected.
func (h *RealtimeHub) ClearHeld(sessionID string) {
	if h == nil || sessionID == "" {
		return
	}
	h.mu.Lock()
	delete(h.held, sessionID)
	h.heldEpoch++
	h.mu.Unlock()
}

// sendHeld sends and forgets the message held for sessionID, if one is held,
// has not expired, and the session's lane is open. A send that finds the lane
// closed again puts the message back for the next connection, unless a newer
// one took its place.
func (h *RealtimeHub) sendHeld(sessionID string) {
	h.mu.Lock()
	held, ok := h.held[sessionID]
	lane := h.connections[sessionID]
	if !ok || lane == nil {
		h.mu.Unlock()
		return
	}
	delete(h.held, sessionID)
	epoch := h.heldEpoch
	h.mu.Unlock()
	if !time.Now().Before(held.expires) {
		return
	}
	if err := h.Send(sessionID, held.message); errors.Is(err, ErrRealtimeConnectionNotFound) {
		h.mu.Lock()
		if h.heldEpoch == epoch {
			h.held[sessionID] = held
		}
		h.mu.Unlock()
	}
}

// Unregister removes the active realtime connection for the given registration
// token only if it still matches the currently registered connection.
func (h *RealtimeHub) Unregister(reg *RealtimeRegistration) bool {
	if h == nil || reg == nil || reg.sessionID == "" || reg.lane == nil {
		return false
	}

	h.mu.RLock()
	lane, ok := h.connections[reg.sessionID]
	h.mu.RUnlock()
	if !ok || lane == nil || lane != reg.lane {
		return false
	}

	lane.mu.Lock()
	if lane.generation != reg.generation || lane.closed {
		lane.mu.Unlock()
		return false
	}
	lane.closed = true
	lane.conn = nil
	lane.generation++
	nextGeneration := lane.generation
	h.mu.Lock()
	if current, ok := h.connections[reg.sessionID]; ok && current == lane && lane.closed && lane.conn == nil && lane.generation == nextGeneration {
		delete(h.connections, reg.sessionID)
	}
	observer := h.laneObserver
	h.mu.Unlock()
	lane.mu.Unlock()
	if observer != nil {
		observer(reg.sessionID, false)
	}

	return true
}

// HasLane reports whether this process holds an open realtime lane for the
// session.
func (h *RealtimeHub) HasLane(sessionID string) bool {
	_, open := h.LaneConnectedAt(sessionID)
	return open
}

// LaneConnectedAt reports when the session's open lane took its current
// connection; open is false when this process holds no open lane for it.
func (h *RealtimeHub) LaneConnectedAt(sessionID string) (connectedAt time.Time, open bool) {
	if h == nil || sessionID == "" {
		return time.Time{}, false
	}
	h.mu.RLock()
	lane := h.connections[sessionID]
	h.mu.RUnlock()
	if lane == nil {
		return time.Time{}, false
	}
	lane.mu.Lock()
	defer lane.mu.Unlock()
	if lane.closed || lane.conn == nil {
		return time.Time{}, false
	}
	return lane.connectedAt, true
}

// LaneSessionIDs lists the sessions with an open lane in this process.
func (h *RealtimeHub) LaneSessionIDs() []string {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	ids := make([]string, 0, len(h.connections))
	for sessionID := range h.connections {
		ids = append(ids, sessionID)
	}
	h.mu.RUnlock()
	return ids
}

// SetLaneObserver installs the lane open/close observer (see laneObserver).
func (h *RealtimeHub) SetLaneObserver(observer func(sessionID string, open bool)) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.laneObserver = observer
	h.mu.Unlock()
}

// Send writes a message to the active connection for the given session.
func (h *RealtimeHub) Send(sessionID string, message any) error {
	if h == nil || sessionID == "" {
		return ErrRealtimeConnectionNotFound
	}

	h.mu.RLock()
	lane, ok := h.connections[sessionID]
	if !ok || lane == nil {
		h.mu.RUnlock()
		return ErrRealtimeConnectionNotFound
	}
	h.mu.RUnlock()

	lane.mu.Lock()
	if lane.closed || lane.conn == nil {
		lane.mu.Unlock()
		return ErrRealtimeConnectionNotFound
	}
	err := lane.conn.WriteJSON(message)
	lane.mu.Unlock()
	return err
}
