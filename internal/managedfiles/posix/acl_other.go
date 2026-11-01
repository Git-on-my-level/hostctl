//go:build !darwin

package posix

// On Linux, POSIX access ACLs are bounded by the group permission bits: when
// an ACL is present, st_mode's group bits are its mask, and the mask caps
// every named-user, named-group and owning-group entry. The copy gate already
// refuses group or world write on the target and on every ancestor, so no
// ACL entry can grant write there. hostctl does not read the ACL xattr itself.
const aclInspection = "posix_acl_bounded_by_group_mode_mask"

func aclFd(int) (string, error)         { return "bounded_by_mode_mask", nil }
func aclAt(int, string) (string, error) { return "bounded_by_mode_mask", nil }
