package proto

// A copy stream (KindCopy) carries one file or folder between the machine a
// client runs on and the machine of a namespace it connected. It opens with a
// MsgCopy, which the other machine's server answers with a MsgOK; then the
// sending end streams the item, entry by entry — a MsgEntry, and for a file
// the MsgData frames of its bytes, the next entry ending it — and a MsgDone.
// The receiving end writes beside the destination under a temporary name,
// moves it into place on the MsgDone, and answers with a MsgOK, so a stream
// that was cut never passes for a copy. Either end reports a failure with a
// MsgError and closes.

// Entry types (see CopyEntry.Type).
const (
	EntryFile = "file"
	EntryDir  = "dir"
	EntryLink = "link"
)

// CopyReq is the payload of a MsgCopy frame, in JSON.
type CopyReq struct {
	// NS is the connected namespace whose machine is the other end.
	NS string `json:"ns"`
	// Upload says the client sends: Path is then the directory on the other
	// machine the item goes into, and Name what it is called there. Otherwise
	// the client receives, and Path is the item on the other machine.
	Upload bool   `json:"upload,omitempty"`
	Path   string `json:"path"`
	Name   string `json:"name,omitempty"`
	// Overwrite lets an upload replace what is called Name already — whole,
	// when it is a folder. Without it the upload is refused.
	Overwrite bool `json:"overwrite,omitempty"`
}

// CopyStat counts what a copy carries. It is the payload, in JSON, of the
// MsgOK that accepts a download — what is about to come, for the progress
// shown — and of a MsgDone: what was sent.
type CopyStat struct {
	// Name is what the item is called, in the MsgOK of a download.
	Name string `json:"name,omitempty"`
	// Files and Bytes count the files and what they hold.
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
	// Skipped is what was left out, as paths within the item: the devices,
	// sockets and pipes a copy can't carry. Only the first few are named, and
	// SkippedMore counts the rest.
	Skipped     []string `json:"skipped,omitempty"`
	SkippedMore int      `json:"skippedMore,omitempty"`
}

// CopyEntry is the payload of a MsgEntry frame, in JSON: one file, folder or
// link of the item copied.
type CopyEntry struct {
	// Path is where the entry is within the item, its elements separated by
	// "/": "" for the item itself, which comes first. A folder comes before
	// what it holds.
	Path string `json:"path,omitempty"`
	// Type is EntryFile, EntryDir or EntryLink.
	Type string `json:"type"`
	// Mode is the permission bits, and MTime when it was last modified, in
	// nanoseconds since the Unix epoch.
	Mode  uint32 `json:"mode,omitempty"`
	MTime int64  `json:"mtime,omitempty"`
	// Size is how much a file held when it was opened, for the progress shown:
	// what counts is the data that follows.
	Size int64 `json:"size,omitempty"`
	// Link is what a link points to, as it is: a link is copied, never followed.
	Link string `json:"link,omitempty"`
}
