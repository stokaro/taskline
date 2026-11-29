package privfile

import (
	"encoding/binary"
	"errors"

	"github.com/go-extras/errx"
	"golang.org/x/sys/unix"
)

// ClearACL removes the extended ACL of path, if any, without following a
// symbolic link. On macOS an ACL is not limited by the mode, and a new
// file or directory inherits the inheritable entries of its parent, so an
// ACL on the data directory could open a 0600 file to other users. A
// setattrlist call with a filesec whose ACL entry count is
// KAUTH_FILESEC_NOACL removes the ACL; the null owner and group GUIDs
// leave the owner and the group as they are (setattrlist(2),
// <sys/kauth.h>). Only the last component of path is not followed: a
// symbolic link earlier in path is, so a caller checks those components
// with Lstat first.
func ClearACL(path string) error {
	const (
		// The attribute is an attrreference_t, two 32-bit words, that
		// points at the kauth_filesec right after it.
		refSize = 8
		// A kauth_filesec without entries: the magic, two GUIDs, the
		// entry count and the flags.
		filesecSize = 4 + 16 + 16 + 4 + 4
		magic       = 0x012cc16d // KAUTH_FILESEC_MAGIC
		noACL       = 0xffffffff // KAUTH_FILESEC_NOACL
	)
	buf := make([]byte, refSize+filesecSize)
	binary.NativeEndian.PutUint32(buf[0:], refSize)
	binary.NativeEndian.PutUint32(buf[4:], filesecSize)
	binary.NativeEndian.PutUint32(buf[refSize:], magic)
	binary.NativeEndian.PutUint32(buf[refSize+36:], noACL)
	attrs := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: unix.ATTR_CMN_EXTENDED_SECURITY}
	return aclResult(path, unix.Setattrlist(path, &attrs, buf, unix.FSOPT_NOFOLLOW))
}

// aclResult is the outcome of removing the ACL of path when setattrlist
// returned err. A volume without extended security, such as a FAT disk or
// some network shares, answers ENOTSUP or EOPNOTSUPP: it has no ACL to
// remove.
func aclResult(path string, err error) error {
	if err == nil || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) {
		return nil
	}
	return errx.Wrap("remove the access control list of "+path, err)
}
