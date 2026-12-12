package vcs

import (
	"context"
	"encoding/json"
)

// Feedback reads the pull request's comments: a bot inline comment starts
// a finding's thread, comments whose parent is one are replies. The
// commit comes from the bot's commit tag (comments posted before the tag
// existed have none, so their Changed stays unknown). Bitbucket Cloud has
// no reactions.
func (b *BitbucketClient) Feedback(ctx context.Context, pr *PR) ([]Feedback, error) {
	self, err := b.selfUUID(ctx)
	if err != nil {
		return nil, err
	}
	type comment struct {
		bbComment
		Parent *struct {
			ID int64 `json:"id"`
		} `json:"parent"`
		Resolution *json.RawMessage `json:"resolution"`
		Links      struct {
			HTML struct {
				Href string `json:"href"`
			} `json:"html"`
		} `json:"links"`
	}
	var out []Feedback
	byID := map[int64]int{}
	var replyTo []int64
	err = b.pages(ctx, b.prPath(pr.Ref)+"/comments?pagelen=100", func(values json.RawMessage) error {
		var page []comment
		if err := json.Unmarshal(values, &page); err != nil {
			return err
		}
		for _, c := range page {
			if c.Deleted {
				continue
			}
			body := fromBitbucketMarkdown(c.Content.Raw)
			bot := bitbucketTrusted(self, c.User.UUID, c.User.Type) || b.signed(pr.Ref, body)
			if c.Parent != nil {
				if !bot {
					replyTo = append(replyTo, c.Parent.ID)
				}
				continue
			}
			if !bot || c.Inline == nil || c.Inline.To == nil {
				continue
			}
			pc, ok := parsePosted(c.Inline.Path, *c.Inline.To, body)
			if !ok {
				continue
			}
			byID[c.ID] = len(out)
			out = append(out, Feedback{Fingerprint: pc.Fingerprint, Path: c.Inline.Path, Line: *c.Inline.To, Commit: taggedCommit(body),
				URL: c.Links.HTML.Href, Question: pc.Question, Resolved: c.Resolution != nil && string(*c.Resolution) != "null", ResolvedKnown: true})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, id := range replyTo {
		if i, ok := byID[id]; ok {
			out[i].Replies++
		}
	}
	markChanged(ctx, b, pr, out)
	return out, nil
}
