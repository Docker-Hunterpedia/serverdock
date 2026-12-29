# Check the packages your apps use

Your apps use packages written by others, and some of them have known security problems. ServerDock can check an app's lock file against a public database. It is off for every app until you switch it on.

## 1. What is sent, and to whom

For an app you switch on, the **names and versions** of its dependencies go to **OSV.dev**, a public database run by Google: now, after each deploy and once a day.

- Names of private packages are sent too, if they are in the lock file.
- Google sees your server's address.
- Your code, variables and logs are not sent.
- What was sent cannot be taken back.

## 2. Turn it on

Open **ShieldDock › App dependencies**, find the app, and click **Turn on**. Only an administrator can do this. Members can look and press **Check now**.

![The list of apps with the state of each check.](images/app-dependencies-list.webp)

The app must be built from a Git repository, on a branch. If the app's repository changes, or ServerDock is restored from a backup, the check waits until an administrator switches it on again.

## 3. Which files are read

`package-lock.json` (version 2 or 3), `pnpm-lock.yaml`, `yarn.lock`, `composer.lock`, `uv.lock`, `poetry.lock`, `requirements.txt` (only lines with `==`), `Cargo.lock` and `go.mod`.

ServerDock looks in the app's folder first, then at the root of the repository.

Left out, and counted as "not checked": packages from a folder of your repository, from a Git address or from another registry named in the file. A `requirements.txt` that names another package source sends nothing. For Go, your own modules and modules of the same owner are not sent. Private npm packages on the public npm registry, and files that do not name their registry, cannot be told apart.

## 4. Read the result

Click **Details**. Each problem shows the package, your version and the versions that fix it. **Known to be harmful** means the package itself is malicious: remove it at once.

**No known problems** appears only when every question was answered and the answer is current. It does not mean your app is safe.

## 5. Fix a problem

Update the package in your project (for example `npm install name@version`), commit the new lock file and deploy. The check runs again after the deploy. **Copy for your AI** copies the package names, versions and ids, so you can ask an AI tool how to update safely.

## 6. Turn it off

Click **Turn off**. The stored list and results are deleted.
