package bus

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/tenfyzhong/agenta/internal/markdown"
)

type discussionDecision struct {
	Text       string   `json:"text,omitempty"`
	Proposal   string   `json:"proposal_ref,omitempty"`
	Unresolved []string `json:"unresolved,omitempty"`
}

func (tx *transaction) selectDiscussionDecision(d *discussion, text, proposal string, unresolved []string) error {
	text = strings.TrimSpace(text)
	if text == "" && proposal == "" {
		if len(unresolved) > 0 {
			return errors.New("record a decision or choose a proposal before adding unresolved items")
		}
		return nil
	}
	if len(text) > 8192 || (text != "" && markdown.ValidateString(text) != nil) {
		return errors.New("decision must be valid Markdown up to 8192 bytes")
	}
	if err := validateOutstanding(unresolved); err != nil {
		return err
	}
	if proposal != "" {
		if !d.includesProposal(proposal) {
			return errors.New("proposal_ref must identify a completed turn, the current completed synthesis, or the discussion's bound plan")
		}
		if _, err := tx.readDocBody(proposal); err != nil {
			return fmt.Errorf("read selected proposal: %w", err)
		}
	}
	d.Decision = &discussionDecision{Text: text, Proposal: proposal, Unresolved: unresolved}
	return nil
}

func (d *discussion) includesProposal(ref string) bool {
	if d.PlanRef == ref {
		return true
	}
	if synthesis := d.Synthesis; synthesis != nil && synthesis.State == "done" && synthesis.ResultRef == ref {
		return true
	}
	for _, round := range d.Rounds {
		for _, turn := range round.Turns {
			if turn.State == "done" && turn.ResultRef == ref {
				return true
			}
		}
	}
	return false
}

func discussionSourcePath(summary string) string {
	return filepath.Join(markdown.ReferenceSources, "discussion-"+summary+".md")
}

func (tx *transaction) discussionPlanSource(discussion string, draft *draft) (string, string, error) {
	d := tx.discussion(discussion)
	if d == nil || d.Owner != tx.me.ID || d.State != discussionStateConcluded || d.SummaryRef == "" || d.Decision == nil {
		return "", "", errors.New("from_discussion requires a concluded discussion with a selected decision")
	}
	summary, err := tx.readDocBody(d.SummaryRef)
	if err != nil {
		return "", "", fmt.Errorf("read discussion conclusion: %w", err)
	}
	source := fmt.Sprintf("Discussion summary ref: `%s`\n\n%s", d.SummaryRef, summary)
	if err := markdown.ValidateString(source); err != nil {
		return "", "", err
	}
	draft.DiscussionSummary, draft.DiscussionDigest = d.SummaryRef, hash(source)
	return discussionSourcePath(d.SummaryRef), source, nil
}

func init() {
	helpTopics["discuss.conclude"].fields["decision"] = "Decision to record in the immutable conclusion, up to 8192 bytes."
	helpTopics["discuss.conclude"].fields["proposal_ref"] = "Select a completed turn, the current completed synthesis result, or the currently bound plan as the decision."
	helpTopics["discuss.conclude"].fields["unresolved"] = "Optional items still open after selecting a decision."
	helpTopics["plan.prepare"].fields["from_discussion"] = "Import the immutable conclusion of a discussion with an explicit selection as a plan reference source."
}
