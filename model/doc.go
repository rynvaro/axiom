// Package model is the model port: the Model and Stream interfaces and
// the normalized request, event, and finish-reason values they exchange.
// A non-streaming provider emits its full text and tool calls as events
// followed by the completed event. Deterministic scripted fakes for
// tests live in model_fake_test.go; they are test support, not a
// production provider adapter. See
// docs/proposals/0002-package-architecture.md for the package-boundary
// decision.
package model
