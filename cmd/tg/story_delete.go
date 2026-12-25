package main

import (
	"context"
	"fmt"
	"io"

	"github.com/go-faster/errors"
	"github.com/spf13/cobra"

	"github.com/gotd/td/tg"
)

// storyDeleteResult is the result of `tg story delete`: the ids Telegram
// reports as deleted, and any asked-for id it did not delete.
type storyDeleteResult struct {
	Peer     string `json:"peer"`
	Deleted  []int  `json:"deleted"`
	NotFound []int  `json:"not_found,omitempty"`
}

// MarshalText renders a short summary.
func (r storyDeleteResult) MarshalText(w io.Writer) error {
	if _, err := fmt.Fprintf(w, "deleted %d stories from %s %v\n", len(r.Deleted), r.Peer, r.Deleted); err != nil {
		return err
	}
	if len(r.NotFound) > 0 {
		_, err := fmt.Fprintf(w, "not deleted (no such story): %v\n", r.NotFound)
		return err
	}
	return nil
}

// newStoryDeleteResult compares the asked-for ids with the ones Telegram
// deleted.
func newStoryDeleteResult(peer string, asked, deleted []int) storyDeleteResult {
	done := make(map[int]bool, len(deleted))
	for _, id := range deleted {
		done[id] = true
	}
	res := storyDeleteResult{Peer: peer, Deleted: deleted}
	if res.Deleted == nil {
		res.Deleted = []int{}
	}
	for _, id := range asked {
		if !done[id] {
			res.NotFound = append(res.NotFound, id)
		}
	}
	return res
}

func (a *app) newStoryDeleteCmd() *cobra.Command {
	var (
		peer string
		yes  bool
	)

	cmd := &cobra.Command{
		Use:   "delete <story-id>...",
		Short: "Delete one or more stories",
		Long: `Delete stories by id from your profile, or from a channel you administer with
--peer (stories.deleteStories). Destructive: requires --yes. The ids are the
story_id values ` + "`tg story post`" + ` reports. An id Telegram did not delete is
listed under not_found, and the command then exits non-zero.`,
		Example: `  tg story delete 2 3 --yes
  tg story delete 7 --peer @mychannel --yes -o json`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				return errors.New("refusing to delete without --yes")
			}
			ids, err := parseIDs(args)
			if err != nil {
				return usageError{err}
			}
			return a.run(cmd.Context(), runParams{auth: authUser}, func(ctx context.Context, api *tg.Client) error {
				m, err := a.manager(api)
				if err != nil {
					return err
				}
				input, err := resolvePeer(ctx, m, peer)
				if err != nil {
					return err
				}
				deleted, err := api.StoriesDeleteStories(ctx, &tg.StoriesDeleteStoriesRequest{Peer: input, ID: ids})
				if err != nil {
					return errors.Wrap(err, "stories.deleteStories")
				}
				res := newStoryDeleteResult(peer, ids, deleted)
				if err := a.printer.Emit(res); err != nil {
					return err
				}
				if len(res.NotFound) > 0 {
					return errors.Errorf("%d of %d stories not deleted", len(res.NotFound), len(ids))
				}
				return nil
			})
		},
	}

	fs := cmd.Flags()
	fs.StringVarP(&peer, "peer", "p", peerMe, "me (your profile) or a channel you administer")
	fs.BoolVar(&yes, "yes", false, "confirm deletion")
	_ = cmd.RegisterFlagCompletionFunc("peer", storyPeerCompletion)
	return cmd
}
