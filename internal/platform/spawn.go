package platform

import "os/exec"

// StartAndReap starts cmd and reaps it in a goroutine once it exits.
//
// Fire-and-forget children (xdg-open / open / explorer for attachments,
// links and folders, and the detached composer/viewer windows) must still
// be waited on: on Unix a child that exits without a Wait stays behind as
// a zombie process for the whole life of the parent, so every attachment
// or link opened used to leave one behind (upstream issue #531).
//
// The caller-visible behaviour matches a bare cmd.Start: a start failure
// is returned exactly as Start returns it, and the child's exit status is
// discarded, so nothing new surfaces in the UI.
func StartAndReap(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
