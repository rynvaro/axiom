package tool

import "testing"

func TestPublicErrorMessage(t *testing.T) {
	if got := (&PublicError{Message: "file not found: report.csv"}).Error(); got != "file not found: report.csv" {
		t.Errorf("PublicError.Error() = %q, want the authorized message verbatim", got)
	}
}

func TestPublicErrorNilReceiver(t *testing.T) {
	// A typed-nil PublicError must not panic when used as an error:
	// Error on a nil receiver returns a fixed string.
	var err *PublicError
	if got := err.Error(); got == "" {
		t.Errorf("(*PublicError)(nil).Error() = %q, want a non-empty fixed string", got)
	}
}

func TestPublicErrorEmptyMessage(t *testing.T) {
	if got := (&PublicError{}).Error(); got != "" {
		t.Errorf("PublicError{}.Error() = %q, want empty (the engine validates nonblank separately)", got)
	}
}
