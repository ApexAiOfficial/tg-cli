package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/go-faster/errors"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/telegram/message/styling"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// TestEditMessageLinkedChannel covers an edit of a channel post whose discussion
// group holds a copy: Telegram answers with two edit updates, the group's first.
func TestEditMessageLinkedChannel(t *testing.T) {
	edited := func(channel int64, id int) tg.UpdateClass {
		return &tg.UpdateEditChannelMessage{Message: &tg.Message{
			ID: id, Message: "new", PeerID: &tg.PeerChannel{ChannelID: channel},
		}}
	}
	var req *tg.MessagesEditMessageRequest
	api := newFuncAPI(t, func(r bin.Encoder) (bin.Encoder, error) {
		e, ok := r.(*tg.MessagesEditMessageRequest)
		if !ok {
			return nil, errors.Errorf("unexpected request %T", r)
		}
		req = e
		return &tg.Updates{Updates: []tg.UpdateClass{edited(2, 95), edited(1, 21)}}, nil
	})

	b := message.NewSender(api).To(&tg.InputPeerSelf{})
	id, err := editMessage(context.Background(), b, 21, styling.Plain("new"))
	if err != nil {
		t.Fatal(err)
	}
	if id != 21 {
		t.Errorf("reported id %d, want the channel post 21", id)
	}
	if req.ID != 21 || req.Message != "new" {
		t.Errorf("request = id %d text %q", req.ID, req.Message)
	}
}

func TestEditMessageErrors(t *testing.T) {
	for _, tc := range []struct {
		rpc     string
		wantErr bool
	}{
		{rpc: tg.ErrMessageNotModified},
		{rpc: tg.ErrMessageIDInvalid, wantErr: true},
	} {
		api := newFuncAPI(t, func(bin.Encoder) (bin.Encoder, error) {
			return nil, tgerr.New(400, tc.rpc)
		})
		b := message.NewSender(api).To(&tg.InputPeerSelf{})
		id, err := editMessage(context.Background(), b, 21, styling.Plain("same"))
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err = %v, want error %v", tc.rpc, err, tc.wantErr)
		}
		if !tc.wantErr && id != 21 {
			t.Errorf("%s: id = %d", tc.rpc, id)
		}
	}
}

// TestEditWithPreviewResult checks that an edit with a chosen preview reports
// its result as a plain text edit does.
func TestEditWithPreviewResult(t *testing.T) {
	groupCopy := &tg.Updates{Updates: []tg.UpdateClass{
		&tg.UpdateEditChannelMessage{Message: &tg.Message{ID: 95, PeerID: &tg.PeerChannel{ChannelID: 2}}},
		&tg.UpdateEditChannelMessage{Message: &tg.Message{ID: 21, PeerID: &tg.PeerChannel{ChannelID: 1}}},
	}}
	for _, tc := range []struct {
		name    string
		rpc     string
		wantErr bool
	}{
		{name: "linked channel"},
		{name: "not modified", rpc: tg.ErrMessageNotModified},
		{name: "failure", rpc: tg.ErrMessageIDInvalid, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newFuncAPI(t, func(r bin.Encoder) (bin.Encoder, error) {
				if _, ok := r.(*tg.MessagesGetWebPagePreviewRequest); ok {
					return &tg.MessagesWebPagePreview{Media: &tg.MessageMediaEmpty{}}, nil
				}
				if tc.rpc != "" {
					return nil, tgerr.New(400, tc.rpc)
				}
				return groupCopy, nil
			})
			id, err := editWithPreview(context.Background(), api, &tg.InputPeerSelf{}, 21, styling.Plain("same"),
				previewOptions{url: "https://example.com"})
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error %v", err, tc.wantErr)
			}
			if !tc.wantErr && id != 21 {
				t.Errorf("id = %d, want 21", id)
			}
		})
	}
}

func TestEditedResultText(t *testing.T) {
	var buf bytes.Buffer
	if err := (editedResult{Peer: "@x", MessageID: 21}).MarshalText(&buf); err != nil {
		t.Fatal(err)
	}
	if got := buf.String(); got != "edited message #21\n" {
		t.Errorf("text = %q", got)
	}
}
