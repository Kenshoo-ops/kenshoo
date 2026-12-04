package check

import (
	"fmt"
	"strconv"
	"time"
)

// The names of the built-in backup-level checks. They are reserved: a configured check cannot
// use them, so a report never has two checks of the same name.
const (
	NameBackupAge  = "backup-age"
	NameBackupSize = "backup-size"
)

// BackupAge judges how old the newest backup is. It needs no restore: it reads the upload time
// the bucket listing gave. now is when the run measured the age, and the same reading is the
// age the report states for the backup, so the two always agree. An upload time ahead of now
// (a skewed clock on the store) is age zero, never negative.
//
// Value is the age in whole seconds.
func BackupAge(modified, now time.Time, max time.Duration) Result {
	age := now.Sub(modified)
	if age < 0 {
		age = 0
	}
	r := Result{
		Name:   NameBackupAge,
		Status: Pass,
		Value:  strconv.FormatInt(int64(age.Seconds()), 10),
		Expect: "<= " + max.String(),
	}
	r.Detail = fmt.Sprintf("the newest backup is %s old, the limit is %s", age.Truncate(time.Second), max)
	if age > max {
		r.Status = Fail
	}
	return r
}

// BackupSize judges whether the newest backup shrank against the one before it. A dump that
// suddenly loses most of its size is the classic sign of a backup that quietly stopped
// including something. previous is nil when the bucket holds no earlier backup: there is
// nothing to compare against, so the check is skipped, not passed.
//
// Value is the size of the newest backup in bytes.
func BackupSize(size int64, previous *int64, minRatio float64) Result {
	r := Result{
		Name:   NameBackupSize,
		Status: Pass,
		Value:  strconv.FormatInt(size, 10),
		Expect: ">= " + strconv.FormatFloat(minRatio, 'g', -1, 64) + " x the previous backup",
	}
	if previous == nil {
		r.Status = Skip
		r.Detail = "only one backup was found, so there is nothing to compare it with"
		return r
	}
	r.Detail = fmt.Sprintf("the newest backup is %d bytes, the previous one %d, the limit is %s of it",
		size, *previous, strconv.FormatFloat(minRatio, 'g', -1, 64))
	if float64(size) < minRatio*float64(*previous) {
		r.Status = Fail
	}
	return r
}
