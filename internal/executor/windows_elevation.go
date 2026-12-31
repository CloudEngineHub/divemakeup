//go:build windows

package executor

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

func queryTokenElevation(tok windows.Token) (ElevationState, error) {
	var elevated uint32
	var retLen uint32
	err := windows.GetTokenInformation(
		tok,
		windows.TokenElevation,
		(*byte)(unsafe.Pointer(&elevated)),
		uint32(unsafe.Sizeof(elevated)),
		&retLen,
	)
	if err != nil {
		return ElevationUnknown, err
	}
	if elevated != 0 {
		return ElevationElevated, nil
	}
	return ElevationStandard, nil
}

func queryTokenIntegrityRID(tok windows.Token) (uint32, error) {
	var needed uint32
	err := windows.GetTokenInformation(tok, windows.TokenIntegrityLevel, nil, 0, &needed)
	if needed == 0 {
		if err != nil {
			return 0, err
		}
		return 0, errors.New("windows integrity: empty TokenIntegrityLevel buffer size")
	}
	buf := make([]byte, needed)
	if err := windows.GetTokenInformation(tok, windows.TokenIntegrityLevel, &buf[0], uint32(len(buf)), &needed); err != nil {
		return 0, err
	}
	if needed < uint32(unsafe.Sizeof(windows.Tokenmandatorylabel{})) {
		return 0, errors.New("windows integrity: truncated TokenMandatoryLabel")
	}
	tml := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&buf[0]))
	sid := tml.Label.Sid
	if sid == nil || !sid.IsValid() {
		return 0, errors.New("windows integrity: invalid mandatory label SID")
	}
	count := sid.SubAuthorityCount()
	if count == 0 {
		return 0, errors.New("windows integrity: mandatory label SID has zero sub-authorities")
	}
	return sid.SubAuthority(uint32(count - 1)), nil
}

func probeProcessIntegrity(pid uint32) (IntegrityInfo, error) {
	if pid == 0 {
		return IntegrityInfo{}, errors.New("windows integrity: zero target pid")
	}
	procHandle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return IntegrityInfo{}, err
	}
	defer func() { _ = windows.CloseHandle(procHandle) }()

	var tok windows.Token
	if err := windows.OpenProcessToken(procHandle, windows.TOKEN_QUERY, &tok); err != nil {
		return IntegrityInfo{}, err
	}
	defer func() { _ = tok.Close() }()

	rid, err := queryTokenIntegrityRID(tok)
	if err != nil {
		return IntegrityInfo{}, err
	}
	return IntegrityInfo{RID: rid, Known: true}, nil
}

func probeSelfIntegrity() (IntegrityInfo, error) {
	// GetCurrentProcessToken returns a pseudo-handle that must not be closed.
	rid, err := queryTokenIntegrityRID(windows.GetCurrentProcessToken())
	if err != nil {
		return IntegrityInfo{}, err
	}
	return IntegrityInfo{RID: rid, Known: true}, nil
}

func probeWindowsHigherIntegrity(targetPID uint32) (blocked bool, targetRID, selfRID uint32, err error) {
	if targetPID == 0 {
		return false, 0, 0, nil
	}
	targetInfo, tErr := probeProcessIntegrity(targetPID)
	selfInfo, sErr := probeSelfIntegrity()
	if tErr == nil && sErr == nil && targetInfo.Known && selfInfo.Known {
		return targetInfo.RID > selfInfo.RID, targetInfo.RID, selfInfo.RID, nil
	}
	// Fallback conservatively to TokenElevation when TokenIntegrityLevel cannot be queried.
	diag := diagnoseWindowsElevation(targetPID)
	probeErr := tErr
	if probeErr == nil {
		probeErr = sErr
	}
	if probeErr == nil {
		probeErr = diag.ProbeErr
	}
	if diag.Target == ElevationUnknown || diag.Self == ElevationUnknown || diag.ProbeErr != nil {
		if probeErr == nil {
			probeErr = diag.ProbeErr
		}
		return true, 0, 0, probeErr
	}
	return diag.Target == ElevationElevated && diag.Self == ElevationStandard, 0, 0, nil
}

func probeProcessElevation(pid uint32) (ElevationState, error) {
	if pid == 0 {
		return ElevationUnknown, nil
	}
	procHandle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ElevationUnknown, err
	}
	defer func() { _ = windows.CloseHandle(procHandle) }()

	var tok windows.Token
	if err := windows.OpenProcessToken(procHandle, windows.TOKEN_QUERY, &tok); err != nil {
		return ElevationUnknown, err
	}
	defer func() { _ = tok.Close() }()

	return queryTokenElevation(tok)
}

func probeSelfElevation() (ElevationState, error) {
	// GetCurrentProcessToken returns a pseudo-handle that must not be closed.
	return queryTokenElevation(windows.GetCurrentProcessToken())
}

func diagnoseWindowsElevation(targetPID uint32) ElevationDiagnosis {
	targetState, targetErr := probeProcessElevation(targetPID)
	selfState, selfErr := probeSelfElevation()
	diag := ElevationDiagnosis{
		Target:    targetState,
		Self:      selfState,
		TargetPID: targetPID,
	}
	if targetErr != nil {
		diag.ProbeErr = targetErr
	} else if selfErr != nil {
		diag.ProbeErr = selfErr
	}
	return diag
}
