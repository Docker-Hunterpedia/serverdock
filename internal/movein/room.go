package movein

// Room for both (D8): the test copies run beside the old apps.

const (
	// DiskKept stays free whatever is copied.
	DiskKept int64 = 1 << 30
	// MinCopyMemory is the least a copy is limited to when the old app has no limit.
	MinCopyMemory int64 = 128 << 20
	// MemoryKept must be available beside the limits of the copies.
	MemoryKept int64 = 100 << 20
)

// Room is what a group's test copies need and whether this server has it.
type Room struct {
	DiskNeed   int64 `json:"disk_need" doc:"bytes, without what is not known yet"`
	MemoryNeed int64 `json:"memory_need" doc:"bytes"`
	Disk       Fact  `json:"disk_fits"`
	Memory     Fact  `json:"memory_fits"`
}

// CopyLimit is the memory limit of an app's test copy: every copy gets one, so that a copy
// that grows does not make the system end an old app. The old limit, else twice the use
// measured now and at least MinCopyMemory.
func CopyLimit(a App) int64 {
	if a.MemoryLimit > 0 {
		return a.MemoryLimit
	}
	return max(2*a.MemoryUse, MinCopyMemory)
}

// RoomFor counts what the copies of these apps need. free and available below zero are not
// known. Swap does not count.
func RoomFor(apps []App, diskFree, memoryAvailable int64) Room {
	r := Room{DiskNeed: DiskKept, MemoryNeed: MemoryKept}
	volumes, images := map[string]bool{}, map[string]bool{}
	sizes, uses := true, true
	for _, a := range apps {
		r.MemoryNeed += CopyLimit(a)
		uses = uses && (a.MemoryLimit > 0 || a.MemoryUse > 0 || a.Running == 0)
		if !images[a.Image] {
			images[a.Image] = true
			r.DiskNeed += a.ImageBytes
		}
		for _, m := range a.Mounts {
			if m.Type != "volume" || volumes[m.Source] {
				continue
			}
			volumes[m.Source] = true
			if m.Bytes < 0 {
				sizes = false
				continue
			}
			r.DiskNeed += m.Bytes
		}
	}
	r.Disk = fits(r.DiskNeed, diskFree, sizes)
	r.Memory = fits(r.MemoryNeed, memoryAvailable, uses)
	return r
}

// fits is no as soon as the known part does not fit, and yes only when all is known.
func fits(need, have int64, known bool) Fact {
	switch {
	case have < 0:
		return Unknown
	case need > have:
		return No
	case !known:
		return Unknown
	}
	return Yes
}
