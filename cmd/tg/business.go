package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/go-faster/errors"
	"github.com/spf13/cobra"

	"github.com/gotd/td/tg"
)

// businessBotsResult is the stable result of `tg business-bots`: the bots connected to this
// account's Telegram Business, and which chats each may see. Recipients are numeric user ids
// only: the command proves a connection's scope without reading any chat.
type businessBotsResult struct {
	Bots []businessBotItem `json:"bots"`
}

type businessBotItem struct {
	BotID    int64  `json:"bot_id"`
	Username string `json:"username,omitempty"`
	// Date is when the bot was connected, Unix seconds.
	Date int `json:"date"`
	// Rights lists the rights granted, by their Bot API names (can_reply, ...).
	Rights []string `json:"rights"`
	// Recipients says which chats the bot may access.
	Recipients businessRecipients `json:"recipients"`
}

type businessRecipients struct {
	ExistingChats bool `json:"existing_chats,omitempty"`
	NewChats      bool `json:"new_chats,omitempty"`
	Contacts      bool `json:"contacts,omitempty"`
	NonContacts   bool `json:"non_contacts,omitempty"`
	// ExcludeSelected inverts the whole selection: the bot may access every private
	// chat except those the kinds above and Users select.
	ExcludeSelected bool `json:"exclude_selected,omitempty"`
	// Users are the selected chats' user ids.
	Users []int64 `json:"users"`
	// ExcludeUsers are the user ids of chats the bot may never access.
	ExcludeUsers []int64 `json:"exclude_users,omitempty"`
}

// businessRightNames maps BusinessBotRights to the Bot API's BusinessBotRights field names.
func businessRightNames(r tg.BusinessBotRights) []string {
	all := []struct {
		on   bool
		name string
	}{
		{r.Reply, "can_reply"},
		{r.ReadMessages, "can_read_messages"},
		{r.DeleteSentMessages, "can_delete_sent_messages"},
		{r.DeleteReceivedMessages, "can_delete_all_messages"},
		{r.EditName, "can_edit_name"},
		{r.EditBio, "can_edit_bio"},
		{r.EditProfilePhoto, "can_edit_profile_photo"},
		{r.EditUsername, "can_edit_username"},
		{r.ViewGifts, "can_view_gifts_and_stars"},
		{r.SellGifts, "can_convert_gifts_to_regular_stars"},
		{r.ChangeGiftSettings, "can_change_gift_settings"},
		{r.TransferAndUpgradeGifts, "can_transfer_and_upgrade_gifts"},
		{r.TransferStars, "can_transfer_stars"},
		{r.ManageStories, "can_manage_stories"},
	}
	names := []string{}
	for _, right := range all {
		if right.on {
			names = append(names, right.name)
		}
	}
	return names
}

func newBusinessBotsResult(res *tg.AccountConnectedBots) businessBotsResult {
	usernames := map[int64]string{}
	for _, u := range res.Users {
		if user, ok := u.AsNotEmpty(); ok && user.Bot {
			usernames[user.ID] = user.Username
		}
	}
	out := businessBotsResult{Bots: []businessBotItem{}}
	for _, b := range res.ConnectedBots {
		rcp := b.Recipients
		users := rcp.Users
		if users == nil {
			users = []int64{}
		}
		out.Bots = append(out.Bots, businessBotItem{
			BotID:    b.BotID,
			Username: usernames[b.BotID],
			Date:     b.Date,
			Rights:   businessRightNames(b.Rights),
			Recipients: businessRecipients{
				ExistingChats:   rcp.ExistingChats,
				NewChats:        rcp.NewChats,
				Contacts:        rcp.Contacts,
				NonContacts:     rcp.NonContacts,
				ExcludeSelected: rcp.ExcludeSelected,
				Users:           users,
				ExcludeUsers:    rcp.ExcludeUsers,
			},
		})
	}
	return out
}

// joinIDs renders ids separated by commas.
func joinIDs(ids []int64) string {
	s := make([]string, 0, len(ids))
	for _, id := range ids {
		s = append(s, strconv.FormatInt(id, 10))
	}
	return strings.Join(s, ",")
}

// MarshalText renders one line per bot.
func (r businessBotsResult) MarshalText(w io.Writer) error {
	if len(r.Bots) == 0 {
		_, err := fmt.Fprintln(w, "no connected business bots")
		return err
	}
	for _, b := range r.Bots {
		parts := []string{fmt.Sprintf("bot_id=%d", b.BotID)}
		if b.Username != "" {
			parts = append(parts, "username=@"+b.Username)
		}
		kinds := []string{}
		for _, k := range []struct {
			on   bool
			name string
		}{
			{b.Recipients.ExistingChats, "existing_chats"},
			{b.Recipients.NewChats, "new_chats"},
			{b.Recipients.Contacts, "contacts"},
			{b.Recipients.NonContacts, "non_contacts"},
			{b.Recipients.ExcludeSelected, "exclude_selected"},
		} {
			if k.on {
				kinds = append(kinds, k.name)
			}
		}
		parts = append(parts,
			"kinds="+strings.Join(kinds, ","),
			"users="+joinIDs(b.Recipients.Users),
		)
		if len(b.Recipients.ExcludeUsers) > 0 {
			parts = append(parts, "exclude_users="+joinIDs(b.Recipients.ExcludeUsers))
		}
		parts = append(parts, "rights="+strings.Join(b.Rights, ","))
		if _, err := fmt.Fprintln(w, strings.Join(parts, " ")); err != nil {
			return err
		}
	}
	return nil
}

func (a *app) newBusinessBotsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "business-bots",
		Short:   "List the bots connected to this account's Telegram Business",
		GroupID: groupProfile,
		Long: `List the chatbots connected to this account's Telegram Business (Settings >
Telegram Business > Chatbots): each bot's id, the rights it holds, and which chats it may
see: the chat kinds it covers and the selected chats' user ids. With exclude_selected the
selection is inverted: the bot may see every private chat except those. Read-only
(account.getConnectedBots); it reads no chat. Needs a Premium account with a connected bot.`,
		Example: `  tg business-bots
  tg business-bots -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.run(cmd.Context(), runParams{auth: authUser}, func(ctx context.Context, api *tg.Client) error {
				res, err := api.AccountGetConnectedBots(ctx)
				if err != nil {
					return errors.Wrap(err, "account.getConnectedBots")
				}
				return a.printer.Emit(newBusinessBotsResult(res))
			})
		},
	}
}
