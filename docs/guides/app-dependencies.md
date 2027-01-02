# Check the packages your apps use

Your apps use packages written by others, and some of them have known security problems. ServerDock can check an app's lock file against a public database. You find it under **ShieldDock**, on the tab **Dependencies**. It is off for every app until you switch it on.

**You need:** to be an administrator, and an app that is built from a Git repository, on a branch.

**It takes** a few minutes for the first check.

## What is sent, and to whom

For an app you switch on, the **names and versions** of its dependencies go to **OSV.dev**, a public database run by Google: now, after each deploy and once a day.

- Names of private packages are sent too, if they are in the lock file.
- If the app's folder has no lock file, the one at the root of the repository is used. It can hold the packages of other apps in the repository, and those are sent too, also of apps whose check is off.
- Google sees your server's address.
- Your code, variables and logs are not sent.
- What was sent cannot be taken back.

In the same dialog you can keep names at home: **Never send names that begin with**, for example `@acme/` or `git.acme.test/`. Those packages are not stored and not sent, only counted as "not checked". The list is shown again only to a signed-in administrator. To change the list, turn the check off and on again.

## Turn it on, step by step

### 1. Open App dependencies

In the menu, press **ShieldDock** (1), then the tab **Dependencies** (2).

![ShieldDock. Highlighted: 1, ShieldDock in the menu; 2, the tab Dependencies.](images/app-dependencies-1-open.webp)

### 2. Read How this works

The first card says what is sent. The same is [above](#what-is-sent-and-to-whom).

![The card How this works.](images/app-dependencies-how.webp)

### 3. Find your app and press Turn on

Each app has one row. In the row of your app, press **Turn on**. Only an administrator sees this button. An app that says **Cannot be checked** has none, and the line beside it says why.

![The list of apps with the state of each check, and Turn on highlighted.](images/app-dependencies-list.webp)

### 4. Keep private names at home, then confirm

Under **Never send names that begin with** (1), give the beginnings of names that must stay private, for example `@acme/` or `git.acme.test/`, separated by spaces. Leave it empty if you have none. Those packages are not stored and not sent, only counted as "not checked". The list is shown again only to a signed-in administrator. To change it, turn the check off and on again. Then press **Turn on and send names** (2).

![The window before the check is turned on. Highlighted: 1, Never send names that begin with; 2, Turn on and send names.](images/app-dependencies-confirm.webp)

### 5. Press Refresh

The row says **Being checked**. Wait a few minutes, then press **Refresh** (the button with two arrows).

![The list while a check runs, with the button Refresh highlighted.](images/app-dependencies-refresh.webp)

### 6. Read the row

| State | What it means |
|---|---|
| **Checked** | The check ran. **Problems** shows how many it found |
| **Being checked** | Wait, then press **Refresh** |
| **Not checked yet** | No check has run |
| **Incomplete** | A question was not answered: the number is "at least" |
| **Old results** or **Unknown** | The answer may not be current |

**No known problems** appears only when something was checked, every question was answered and the answer is current. It always says how many packages were not checked. It does not mean your app is safe. **Incomplete** stays until a whole check has run. One check keeps at most 5,000 problems; past that the app reads **Incomplete**.

### 7. Open Details

When problems were found, press **Details** beside the app.

![The list of apps with the button Details highlighted.](images/app-dependencies-details.webp)

### 8. Read the problems and copy them

Each problem shows the package, your version and the versions that fix it. Its number opens its page on osv.dev. **Copy for your AI** copies the package names, versions, ids and fixed versions, so you can ask an AI tool how to update safely. Press **Close** when you are done.

![The problems of an app, with Copy for your AI highlighted.](images/app-dependencies-result.webp)

A package marked **Known to be harmful** must be removed at once. Then change the passwords and keys the app can read.

## Fix a problem

1. Update the package in your project, for example `npm install name@version`.
2. Commit the new lock file and deploy. The check runs again after the deploy.
3. To check again without a deploy, press **Check now**, wait, and press **Refresh**.

   ![The list of apps with the button Check now highlighted.](images/app-dependencies-check-now.webp)

## Turn it off

1. Press **Turn off** beside the app.

   ![The list of apps with the button Turn off highlighted.](images/app-dependencies-off.webp)

2. Press **Turn off** in the window. The stored list and results are deleted. What was already sent cannot be taken back.

   ![The window Stop checking shop/web, with Turn off highlighted.](images/app-dependencies-off-confirm.webp)

## If something goes wrong

| What you see | What to do |
|---|---|
| **Cannot be checked** | The app is not built from a Git repository, or its lock file is not one that is read |
| **Waiting for an administrator** | The app's repository changed, or ServerDock was restored from a backup. An administrator presses **Turn on** again |
| **Incomplete** | A question was not answered. It stays until a whole check has run |

## Which files are read

`package-lock.json` (version 2 or 3), `pnpm-lock.yaml`, `yarn.lock`, `composer.lock`, `uv.lock`, `poetry.lock`, `requirements.txt` (only lines with `==`), `Cargo.lock` and `go.mod`.

ServerDock looks in the app's folder first, then at the root of the repository. `Gemfile.lock` is not read yet, and the page says so.

A package is checked only when ServerDock can read where it comes from and that is the public registry. Everything else is left out and counted as "not checked": folders of your repository, Git addresses, other registries, npm and classic Yarn entries without an address, and lines it does not understand. A `requirements.txt` that names another package source sends nothing. So does one with `--trusted-host` for a host other than PyPI's own: that line is written for a private index, which may be named somewhere else.

pip understands far more in `requirements.txt` than ServerDock reads: quoted options, backslashes, variables, other kinds of line ends and encodings. ServerDock reads only the plain form that `pip freeze` and `pip-compile` write. With anything else in the file it says that it cannot read it safely, and sends nothing of it. A file that pulls in another one with `-r` or `-c` is different: ServerDock does not open the second file, so it cannot see a private package index named there, and the names in the first file are sent. In that case leave the check off, or use **Never send names that begin with**.

For Go, your own modules and modules of the same owner are not sent.

Some files do not always name the source: pnpm, Yarn 2 and later, `requirements.txt`, Poetry and `go.mod`. A private package in them that looks like a public one is sent. So are private packages on the public npm registry. If this app uses private packages in such a file and their names must stay secret, leave the check off, or name their beginnings in **Never send names that begin with**.

