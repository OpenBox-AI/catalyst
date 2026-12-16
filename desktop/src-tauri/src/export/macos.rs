use std::fs::File;
use std::io;
use std::os::fd::AsRawFd;
use std::os::raw::{c_int, c_void};

extern "C" {
    fn acl_init(count: c_int) -> *mut c_void;
    fn acl_set_fd(fd: c_int, acl: *mut c_void) -> c_int;
    fn acl_free(acl: *mut c_void) -> c_int;
}

pub(super) fn clear_acl(file: &File) -> io::Result<()> {
    // A 0700 directory may still inherit extended ACL entries. Set an empty
    // ACL before the sidecar writes into the directory.
    // SAFETY: The file descriptor stays open and acl remains valid until freed.
    unsafe {
        let acl = acl_init(0);
        if acl.is_null() {
            return Err(io::Error::last_os_error());
        }
        let result = if acl_set_fd(file.as_raw_fd(), acl) == 0 {
            Ok(())
        } else {
            let error = io::Error::last_os_error();
            match error.raw_os_error() {
                Some(libc::ENOTSUP | libc::EOPNOTSUPP) => Ok(()),
                _ => Err(error),
            }
        };
        acl_free(acl);
        result
    }
}
