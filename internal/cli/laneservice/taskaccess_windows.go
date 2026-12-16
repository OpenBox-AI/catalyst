//go:build windows

package laneservice

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Task Scheduler maps GENERIC_ALL to file rights. Some registrations also
// contain a redundant read ACE for the interactive principal (MS-TSCH 3.2.5.4.2).
func platformTaskAccess(sddl, user string) (taskAccess, error) {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return taskAccess{}, errors.New("invalid Windows task security descriptor")
	}
	control, _, err := sd.Control()
	if err != nil {
		return taskAccess{}, err
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return taskAccess{}, errors.New("Windows task lacks a restrictive DACL")
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return taskAccess{}, err
	}
	if owner != nil && owner.String() != user && !owner.IsWellKnown(windows.WinLocalSystemSid) {
		return taskAccess{}, errors.New("Windows task security descriptor has an unexpected owner")
	}
	group, _, err := sd.Group()
	if err != nil {
		return taskAccess{}, err
	}
	if control&windows.SE_SACL_PRESENT != 0 {
		return taskAccess{}, errors.New("Windows task has an unexpected audit descriptor")
	}
	const full = windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x1ff
	var userRights, systemRights windows.ACCESS_MASK
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return taskAccess{}, err
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags != 0 {
			return taskAccess{}, errors.New("Windows task has an inherited or unsupported access rule")
		}
		rights := ace.Mask
		for _, mapping := range [...]struct{ generic, specific windows.ACCESS_MASK }{
			{windows.GENERIC_ALL, full}, {windows.GENERIC_READ, windows.FILE_GENERIC_READ},
			{windows.GENERIC_WRITE, windows.FILE_GENERIC_WRITE}, {windows.GENERIC_EXECUTE, windows.FILE_GENERIC_EXECUTE},
		} {
			if rights&mapping.generic != 0 {
				rights = (rights &^ mapping.generic) | mapping.specific
			}
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		switch {
		case sid.String() == user:
			userRights |= rights
		case sid.IsWellKnown(windows.WinLocalSystemSid):
			systemRights |= rights
		default:
			return taskAccess{}, errors.New("Windows task grants access to another account")
		}
	}
	if userRights != full || systemRights != full {
		return taskAccess{}, errors.New("Windows task permissions differ from the account and SYSTEM grants")
	}
	const inheritance = windows.SE_DACL_PROTECTED | windows.SE_DACL_AUTO_INHERIT_REQ | windows.SE_DACL_AUTO_INHERITED
	access := taskAccess{inheritance: uint16(control & inheritance)}
	if owner != nil {
		access.owner = owner.String()
	}
	if group != nil {
		access.group = group.String()
	}
	return access, nil
}
