//go:build !windows

package executor

func diagnoseWindowsElevation(targetPID uint32) ElevationDiagnosis {
	return ElevationDiagnosis{
		Target:    ElevationUnknown,
		Self:      ElevationUnknown,
		TargetPID: targetPID,
	}
}

func probeWindowsHigherIntegrity(targetPID uint32) (blocked bool, targetRID, selfRID uint32, err error) {
	_ = targetPID
	return false, 0, 0, nil
}
