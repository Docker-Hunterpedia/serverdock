package deploy

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"unsafe"
)

// These tests change every field of a type once, so that a field added later and forgotten
// in a comparison fails here. A field that is left out on purpose is named with the test.

// settable makes an unexported field settable.
func settable(v reflect.Value) reflect.Value {
	if v.CanSet() {
		return v
	}
	return reflect.NewAt(v.Type(), unsafe.Pointer(v.UnsafeAddr())).Elem()
}

// visit walks every leaf of v in a fixed order. It gives each a value (pointers and
// slices get one element) and changes the leaf or slice number change; -1 changes none.
// It returns the path of that leaf, or "" when there is no such number.
func visit(v reflect.Value, path string, n *int, change int) string {
	v = settable(v)
	hit := func() bool { *n++; return *n-1 == change }
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(hit())
	case reflect.Int, reflect.Int64:
		v.SetInt(2)
		if hit() {
			v.SetInt(3)
			return path
		}
		return ""
	case reflect.String:
		v.SetString("a")
		if hit() {
			v.SetString("b")
			return path
		}
		return ""
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		return visit(v.Elem(), path, n, change)
	case reflect.Slice:
		longer := hit()
		size := 1
		if longer {
			size = 2
		}
		v.Set(reflect.MakeSlice(v.Type(), size, size))
		found := ""
		for i := range size {
			// The second element is never a change of its own.
			m, c := n, change
			if i > 0 {
				m, c = new(int), -1
			}
			found += visit(v.Index(i), path+"[]", m, c)
		}
		if longer {
			return path + " (length)"
		}
		return found
	case reflect.Array, reflect.Map, reflect.Interface, reflect.Float32, reflect.Float64:
		panic("visit: teach it " + v.Kind().String() + " at " + path)
	case reflect.Struct:
		found := ""
		for i := range v.NumField() {
			found += visit(v.Field(i), path+"."+v.Type().Field(i).Name, n, change)
		}
		return found
	default:
		panic(fmt.Sprintf("visit: teach it %s at %s", v.Kind(), path))
	}
	if v.Kind() == reflect.Bool && v.Bool() {
		return path
	}
	return ""
}

// eachChange calls check with a full value and a copy that differs in one leaf.
func eachChange[T any](t *testing.T, skip []string, check func(path string, was, now T)) {
	t.Helper()
	leaves := 0
	for i := 0; ; i++ {
		var was, now T
		n := 0
		visit(reflect.ValueOf(&was).Elem(), "", &n, -1)
		n = 0
		path := visit(reflect.ValueOf(&now).Elem(), "", &n, i)
		if path == "" {
			break
		}
		leaves++
		if !slices.ContainsFunc(skip, func(s string) bool { return path == s }) {
			check(path, was, now)
		}
	}
	if leaves == 0 {
		t.Fatal("no field was changed")
	}
}

func TestEveryProcessFieldIsCompared(t *testing.T) {
	eachChange(t, nil, func(path string, was, now Process) {
		if !was.equal(was) || was.equal(now) {
			t.Errorf("Process.equal does not see %s", path)
		}
	})
}

func TestEveryFrozenFieldIsCompared(t *testing.T) {
	// The version numbers are for display; their ids are compared.
	eachChange(t, []string{".envNumber", ".fileNumber"}, func(path string, was, now frozen) {
		if !was.equal(was, true) || was.equal(now, true) {
			t.Errorf("frozen.equal does not see %s", path)
		}
	})
}

func TestEveryFrozenFieldIsApplied(t *testing.T) {
	// The lost marks only refuse a deploy; the source's switch says whether a config file
	// is laid over the settings.
	eachChange(t, []string{".lost", ".filesLost", ".git", ".configPath", ".staticFolder"}, func(path string, was, now frozen) {
		var a, b Snapshot
		was.apply(&a, "blue_green", false)
		now.apply(&b, "blue_green", false)
		if reflect.DeepEqual(a, b) {
			t.Errorf("apply does not record %s", path)
		}
	})
}

func TestEverySnapshotSettingIsShownAsDifferent(t *testing.T) {
	// Not settings of the service: the format, what the pull found, numbers whose ids are
	// compared, what only one kind of deploy carries.
	skip := []string{".V", ".ImageID", ".RepoDigest", ".EnvVersion", ".FileVersion", ".StrategyForced", ".PinDigest", ".FromRef", ".MajorOK", ".Move"}
	eachChange(t, skip, func(path string, was, now Snapshot) {
		if len(path) > 7 && path[:8] == ".Switch." {
			return // a data switch is one deploy's, not a setting
		}
		if len(snapshotDiffers(was, was)) != 0 || len(snapshotDiffers(was, now)) == 0 {
			t.Errorf("snapshotDiffers does not see %s", path)
		}
	})
}
