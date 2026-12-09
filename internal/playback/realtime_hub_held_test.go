package playback

import (
	"testing"
	"time"
)

func TestRealtimeHubSendWhenConnected(t *testing.T) {
	t.Run("an open lane gets the message now", func(t *testing.T) {
		hub := NewRealtimeHub()
		conn := &dispatchTestConn{}
		hub.Register("s1", conn)
		sent, err := hub.SendWhenConnected("s1", "notice", time.Minute)
		if !sent || err != nil || len(conn.sent()) != 1 {
			t.Fatalf("sent=%v err=%v messages=%v, want one message sent now", sent, err, conn.sent())
		}
	})

	t.Run("a message waits for the lane and is sent once", func(t *testing.T) {
		hub := NewRealtimeHub()
		sent, err := hub.SendWhenConnected("s1", "first", time.Minute)
		if sent || err != nil {
			t.Fatalf("sent=%v err=%v, want held", sent, err)
		}
		if _, err := hub.SendWhenConnected("s1", "second", time.Minute); err != nil {
			t.Fatal(err)
		}
		other := &dispatchTestConn{}
		hub.Register("s2", other)
		conn := &dispatchTestConn{}
		reg := hub.Register("s1", conn)
		if got := conn.sent(); len(got) != 1 || got[0] != "second" {
			t.Fatalf("messages = %v, want only the newer held message", got)
		}
		if len(other.sent()) != 0 {
			t.Fatalf("another session got %v", other.sent())
		}
		hub.Unregister(reg)
		again := &dispatchTestConn{}
		hub.Register("s1", again)
		if len(again.sent()) != 0 {
			t.Fatalf("a reconnect got %v again", again.sent())
		}
	})

	t.Run("a cleared message is not sent", func(t *testing.T) {
		hub := NewRealtimeHub()
		if _, err := hub.SendWhenConnected("s1", "stale", time.Minute); err != nil {
			t.Fatal(err)
		}
		hub.ClearHeld("s1")
		conn := &dispatchTestConn{}
		hub.Register("s1", conn)
		if len(conn.sent()) != 0 {
			t.Fatalf("messages = %v, want none", conn.sent())
		}
	})

	t.Run("an expired message is dropped", func(t *testing.T) {
		hub := NewRealtimeHub()
		if _, err := hub.SendWhenConnected("s1", "stale", time.Nanosecond); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
		conn := &dispatchTestConn{}
		hub.Register("s1", conn)
		if len(conn.sent()) != 0 {
			t.Fatalf("messages = %v, want none", conn.sent())
		}
	})
}
