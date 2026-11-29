//go:build unix && !darwin

package privfile

// ClearACL does nothing outside macOS. On Linux a POSIX ACL that a new
// file inherits from its directory is limited by the mode the file is
// created with: the group bits become the ACL mask, so a 0600 file and a
// 0700 directory grant nothing to other users whatever the inherited
// entries say. Other Unix systems are not supported targets; this keeps
// the package building there.
func ClearACL(string) error { return nil }
