package checks

// UnitWanted is the table of unit settings that `doctor` holds `systemctl show` against.
// The installer's unit template must keep it true; a test in cmd/serverdock compares them.
func UnitWanted() [][2]string { return unitWanted() }
