# 0041 — A Compose file and the panel: what wins

**Status:** accepted for plan 0044, track B. **Date:** 2026-12-24.

**Context.** A stack is applied from a file and then changed on the service pages. Applying the file again must not undo those changes without a word, and the file must still be able to change what it asks for. A comparison of the file with the app alone cannot tell who changed a setting.

**Decision.**

1. **Three values are compared** for each setting: what the file said when it was last applied (kept sealed), what it says now, and what the app has now. When only the file changed, its value is taken. When only the app changed, the app's stays. When both changed, or the last value is not known, the person chooses. "Not set" is a value in all three.
2. **Nothing is decided unseen.** Changing an existing stack needs the digest of a check, which covers the file, the app and the last file.
3. **What the file cannot say, it does not change.** A variable without a value leaves the app's setting, unless the person chooses to empty it. A file never deletes a service, a volume or data, never takes a port away from a service and never raises the copies of an app that exists. The one exception: when what the file said last time is not known, a higher number is shown and the person may choose it.
4. **A newer version of the same image stays,** since the app may have got it by itself (ADR 0024).
5. **A service built from Git or an upload is left as it is.**

**Consequences.**

- The last file's values, secret ones included, are stored sealed until the next apply.
- A stack from before this, or a lost key, is asked about every difference once.
- A setting added to the reader needs a row in the comparison; a test fails without it.
