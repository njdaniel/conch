package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/njdaniel/conch/pkg/schema"
)

// The events socket hands on conch.blocks_changed.v1 (issue #2049).
func TestSubscribeEventsBlocksChanged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		_ = wsjson.Write(r.Context(), conn, schema.BlocksChangedV1{Schema: schema.BlocksChangedSchemaV1})
		_ = conn.Close(websocket.StatusNormalClosure, "done")
	}))
	defer srv.Close()
	client, err := NewClient(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	var got int
	err = client.SubscribeEvents(context.Background(), "general", 0, EventHandler{BlocksChanged: func(schema.BlocksChangedV1) error {
		got++
		return nil
	}})
	if websocket.CloseStatus(err) != websocket.StatusNormalClosure || got != 1 {
		t.Fatalf("got %d signals, err %v; want one and a normal close", got, err)
	}
}
