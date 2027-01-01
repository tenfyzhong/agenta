package board

// DiscussionStateAllowsContinue reports whether the owner can steer a
// discussion from its current state.
func DiscussionStateAllowsContinue(state string) bool {
	switch state {
	case "awaiting_reply", "max_rounds", "converged", "synthesized":
		return true
	default:
		return false
	}
}
