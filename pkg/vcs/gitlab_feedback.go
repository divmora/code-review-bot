package vcs

import (
	"cmp"
	"context"
	"fmt"
	"strconv"
)

// Feedback reads the merge request's discussions: a bot note with a
// position starts a finding's thread; later notes by others are replies.
// Reactions are award emoji on the bot's note (one call per comment).
func (g *GitLabClient) Feedback(ctx context.Context, pr *PR) ([]Feedback, error) {
	self, err := g.selfID(ctx)
	if err != nil {
		return nil, err
	}
	type note struct {
		ID     int64 `json:"id"`
		Author struct {
			ID int64 `json:"id"`
		} `json:"author"`
		Body       string `json:"body"`
		System     bool   `json:"system"`
		Resolvable bool   `json:"resolvable"`
		Resolved   bool   `json:"resolved"`
		Position   *struct {
			NewPath   string `json:"new_path"`
			NewLine   int    `json:"new_line"`
			OldLine   int    `json:"old_line"` // alone on a removed line
			HeadSHA   string `json:"head_sha"`
			LineRange *struct {
				Start struct {
					NewLine int `json:"new_line"`
				} `json:"start"`
			} `json:"line_range"`
		} `json:"position"`
	}
	var out []Feedback
	var noteIDs []int64
	err = g.pages(ctx, g.mrPath(pr.Ref)+"/discussions", func(raw []byte) error {
		var page []struct {
			Notes []note `json:"notes"`
		}
		if err := jsonUnmarshal(raw, &page); err != nil {
			return err
		}
		for _, d := range page {
			if len(d.Notes) == 0 {
				continue
			}
			first := d.Notes[0]
			own := strconv.FormatInt(first.Author.ID, 10) == self
			if first.System || first.Position == nil || !own && !g.signed(pr.Ref, first.Body) {
				continue
			}
			p := first.Position
			line := cmp.Or(p.NewLine, p.OldLine)
			pc, ok := parsePosted(p.NewPath, line, first.Body)
			if !ok {
				continue
			}
			fb := Feedback{Fingerprint: pc.Fingerprint, Path: p.NewPath, Line: line, Commit: p.HeadSHA, Question: pc.Question,
				Resolved: first.Resolved, ResolvedKnown: first.Resolvable, ReactionsKnown: true}
			if p.LineRange != nil && p.LineRange.Start.NewLine > 0 && p.LineRange.Start.NewLine < p.NewLine {
				fb.StartLine = p.LineRange.Start.NewLine
			}
			if pr.URL != "" {
				fb.URL = fmt.Sprintf("%s#note_%d", pr.URL, first.ID)
			}
			for _, n := range d.Notes[1:] {
				if !n.System && strconv.FormatInt(n.Author.ID, 10) != self && !g.signed(pr.Ref, n.Body) {
					fb.Replies++
				}
			}
			out = append(out, fb)
			noteIDs = append(noteIDs, first.ID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i, id := range noteIDs {
		var awards []struct {
			Name string `json:"name"`
		}
		if _, err := g.r.do(ctx, "GET", fmt.Sprintf("%s/notes/%d/award_emoji?per_page=100", g.mrPath(pr.Ref), id), nil, &awards); err != nil {
			out[i].ReactionsKnown = false
			continue
		}
		for _, a := range awards {
			switch a.Name {
			case "thumbsup":
				out[i].ThumbsUp++
			case "thumbsdown":
				out[i].ThumbsDown++
			}
		}
	}
	markChanged(ctx, g, pr, out)
	return out, nil
}
