// Package proto is what cellar and its dialog helper (gtkdialog) say to
// each other. cellar writes Msgs to the helper's stdin, one JSON object a
// line; the helper answers on stdout with one word a line: Ready once its
// window is built, then Cancel or Close when the user presses the button
// (or closes the window). The helper is a plain renderer: wording,
// language and timing are cellar's.
package proto

// Ops of a Msg.
const (
	OpSetup  = "setup"  // Title, Note, Text (the button), Action
	OpRows   = "rows"   // Rows replace the lines shown, all waiting
	OpRow    = "row"    // ID's State and Detail
	OpFooter = "footer" // Text below the lines, selectable: an error; Note replaces the note
	OpButton = "button" // Text, Action, Enabled
	OpShow   = "show"   // show the window, if not yet
	OpQuit   = "quit"   // close it and exit
)

// States of a row.
const (
	Wait = "wait"
	Run  = "run"
	OK   = "ok"
	Fail = "fail"
	Skip = "skip"
)

// The helper's answers; an Action is answered with itself.
const (
	Ready  = "ready"
	Cancel = "cancel"
	Close  = "close"
)

type Msg struct {
	Op      string `json:"op"`
	Title   string `json:"title,omitempty"`
	Note    string `json:"note,omitempty"`
	Rows    []Row  `json:"rows,omitempty"`
	ID      string `json:"id,omitempty"`
	State   string `json:"state,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Text    string `json:"text,omitempty"`
	Action  string `json:"action,omitempty"` // Cancel or Close
	Enabled bool   `json:"enabled,omitempty"`
}

type Row struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
