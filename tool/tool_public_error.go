package tool

// PublicError is an executor error whose Message is safe to show the
// model. The executor author explicitly owns the safety of Message:
// validation cannot detect secrets. The engine adopts Message only
// when it passes validation — nonblank, valid UTF-8, and at most
// 4096 UTF-8 bytes — and otherwise falls back to the generic tool
// failure. See docs/proposals/0004-public-tool-errors.md for the
// accepted contract, including precedence and visibility.
type PublicError struct {
	// Message is the safe failure message, authorized for the model.
	Message string
}

// Error returns Message, or a fixed string for a nil receiver.
// Callers must not use Error on an enclosing wrapper: the engine
// reads the Message field of the matched PublicError only.
func (e *PublicError) Error() string {
	if e == nil {
		return "tool public error"
	}
	return e.Message
}
