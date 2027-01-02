package updater

// DiskHealth classifies the free space of the appliance's disk: "ok",
// "low" below 2 GB or 15 percent, "critical" below 512 MB or 5 percent. A
// total of 0 judges the free bytes alone.
func DiskHealth(free, total int64) string {
	const (
		criticalBytes int64 = 512 << 20
		lowBytes      int64 = 2 << 30
	)
	if free < criticalBytes || (total > 0 && free*100/total < 5) {
		return "critical"
	}
	if free < lowBytes || (total > 0 && free*100/total < 15) {
		return "low"
	}
	return "ok"
}
