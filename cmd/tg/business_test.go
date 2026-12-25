package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/gotd/td/tg"

	"github.com/gotd/cli/internal/output"
)

func connectedBotsFixture() *tg.AccountConnectedBots {
	return &tg.AccountConnectedBots{
		ConnectedBots: []tg.ConnectedBot{{
			BotID: 5550001111,
			Date:  1700000000,
			Rights: tg.BusinessBotRights{
				Reply: true, ReadMessages: true, DeleteSentMessages: true, DeleteReceivedMessages: true,
			},
			Recipients: tg.BusinessBotRecipients{Users: []int64{5550002222}},
		}},
		Users: []tg.UserClass{
			&tg.User{ID: 5550001111, Username: "ExampleComms_bot", Bot: true},
			// A selected chat's user: its name and username are not part of the result.
			&tg.User{ID: 5550002222, Username: "customer", FirstName: "Private"},
		},
	}
}

func TestBusinessBotsResult(t *testing.T) {
	got := newBusinessBotsResult(connectedBotsFixture())
	if len(got.Bots) != 1 {
		t.Fatalf("bots = %d, want 1", len(got.Bots))
	}
	b := got.Bots[0]
	if b.BotID != 5550001111 || b.Username != "ExampleComms_bot" || b.Date != 1700000000 {
		t.Errorf("bot = %+v", b)
	}
	wantRights := "can_reply,can_read_messages,can_delete_sent_messages,can_delete_all_messages"
	if strings.Join(b.Rights, ",") != wantRights {
		t.Errorf("rights = %v, want %s", b.Rights, wantRights)
	}
	if len(b.Recipients.Users) != 1 || b.Recipients.Users[0] != 5550002222 {
		t.Errorf("users = %v", b.Recipients.Users)
	}
	if b.Recipients.ExistingChats || b.Recipients.NewChats || b.Recipients.ExcludeSelected {
		t.Errorf("only selected chats were chosen: %+v", b.Recipients)
	}
}

func TestBusinessBotsJSONNamesNoRecipient(t *testing.T) {
	var buf bytes.Buffer
	p := output.New(output.JSON, &buf)
	if err := p.Emit(newBusinessBotsResult(connectedBotsFixture())); err != nil {
		t.Fatal(err)
	}
	// Recipients are ids: nothing else about a selected chat's person is printed.
	for _, leak := range []string{"customer", "Private"} {
		if strings.Contains(buf.String(), leak) {
			t.Errorf("output %q names a recipient (%q)", buf.String(), leak)
		}
	}
	var env struct {
		Data businessBotsResult `json:"data"`
	}
	if err := json.Unmarshal(buf.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Data.Bots[0].Recipients.Users[0] != 5550002222 {
		t.Errorf("json = %s", buf.String())
	}
}

func TestBusinessBotsText(t *testing.T) {
	var buf bytes.Buffer
	if err := newBusinessBotsResult(connectedBotsFixture()).MarshalText(&buf); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"bot_id=5550001111", "username=@ExampleComms_bot", "users=5550002222", "kinds= "} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("text %q missing %q", buf.String(), want)
		}
	}
	if strings.Contains(buf.String(), "exclude_users") {
		t.Errorf("text %q lists exclusions of a bot without any", buf.String())
	}

	// A chat the bot may never access is part of its scope.
	res := connectedBotsFixture()
	res.ConnectedBots[0].Recipients = tg.BusinessBotRecipients{ExistingChats: true, ExcludeUsers: []int64{5550003333, 5550004444}}
	buf.Reset()
	if err := newBusinessBotsResult(res).MarshalText(&buf); err != nil {
		t.Fatal(err)
	}
	if want := "kinds=existing_chats users= exclude_users=5550003333,5550004444 rights="; !strings.Contains(buf.String(), want) {
		t.Errorf("text %q missing %q", buf.String(), want)
	}

	buf.Reset()
	if err := newBusinessBotsResult(&tg.AccountConnectedBots{}).MarshalText(&buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "no connected business bots") {
		t.Errorf("empty text = %q", buf.String())
	}
}

func TestRunBusinessBotsRPC(t *testing.T) {
	api, mock := newTestAPI(t)
	mock.ExpectCall(&tg.AccountGetConnectedBotsRequest{}).ThenResult(connectedBotsFixture())
	res, err := api.AccountGetConnectedBots(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := newBusinessBotsResult(res); got.Bots[0].Recipients.Users[0] != 5550002222 {
		t.Errorf("result = %+v", got)
	}
}
