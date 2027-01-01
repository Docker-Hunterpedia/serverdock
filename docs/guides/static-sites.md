# Static sites

A static site is a set of finished files, such as HTML, CSS and pictures. ServerDock takes them out of the build and serves them from its proxy, so the site has no container of its own and uses no memory of its own. You make one from a project under **Projects**.

**You need:** to be an administrator, a project, and the files in a git repository or in a Docker image, with an `index.html`.

**It takes** about 5 minutes.

## Make one, step by step

### 1. Choose Static site

Open a new, empty project (**Projects**, **Create project**) and press **Static site**. In a project that already has services, press **Create**, then **Application**, and choose **Static site** under **Runs from**.

![A new project with its ways to start. Highlighted: Static site.](images/static-sites-1-choose.webp)

### 2. Say where the files are

Choose **A git repository** (1) or **A Docker image**, and give a **Name**. For git, type the **Repository address** (2) and the **Branch**. Then name the **Folder with the files** (3).

![The form with an example repository. Highlighted: 1, A git repository; 2, Repository address; 3, Folder with the files.](images/static-sites-2-files.webp)

The first `/` of the folder decides where it is taken from:

| Folder | Taken from | Example |
|---|---|---|
| Does not start with `/` | The repository, as it is. ServerDock runs no build | `public` |
| Starts with `/` | The image: the one you named, or the one the repository's Dockerfile builds | `/usr/share/nginx/html` |

ServerDock does not guess a framework. To build a site with Node or another tool, use a Dockerfile whose last stage holds the finished files.

**Everything with an ordinary name in this folder becomes public:** backup files, source maps and config files too.

### 3. Create it

Tick **Single-page app** (1) only if your app handles its addresses itself. With it on, an unknown path without a file extension gets `index.html`. Otherwise the visitor gets your `404.html`, or a plain "not found". You can give a **Domain** on the same page ([how DNS must be set](first-deploy.md#put-it-on-https)). Press **Create and deploy** (2).

![The end of the form. Highlighted: 1, Single-page app; 2, Create and deploy.](images/static-sites-3-create.webp)

### 4. Check that it is published

On the service's page the card **Static site** says **Published** with the version. Add a domain there if you gave none.

![The card Static site of a published site. Highlighted: the line that says which version is published.](images/static-sites-4-published.webp)

## Change the folder later

Further down the same page, change **Folder with the files** (1) or **Single-page app** (2) and press **Save settings** (3). The change is used by the next deploy or build.

![The settings of a static site. Highlighted: 1, Folder with the files; 2, Single-page app; 3, Save settings.](images/static-sites-5-settings.webp)

An app cannot become a static site later, or the other way round.

## What a deploy does

The new files are unpacked beside the old ones, checked for an `index.html`, and then switched in one step. A failed deploy leaves the live site as it is. The state is **Published**, never "Running". A rollback publishes the files of the older version again.

- At most 50,000 files and folders, and 1 GiB. Links and special files are skipped, and the deploy page counts them.
- While it publishes, a site can need twice its size on the disk.
- Files whose name begins with a dot are not served, except `/.well-known/`. A folder is never listed.

Domains, HTTPS, logins, redirects and app protection work as for every app. Restart, jobs, workers, volumes, extra TCP and UDP ports and live output do not exist for a static site. It runs on the panel's own server only.

## If something goes wrong

| What you see | What to do |
|---|---|
| The deploy fails and says there is no `index.html` | Check **Folder with the files**: it must be the folder that holds `index.html`. See [why a deploy failed](why-a-deploy-failed.md). |
| The site is too large | Publish only the built files, not the whole repository. |
| An old file is still shown | See the next section. |

## Behind a CDN

Files other than HTML carry no `Cache-Control` unless the site has logins or limits who may visit. Cloudflare keeps many file types by default, so it can go on serving an old file after a deploy, and also after you switch protection on. Purge its cache after either. Files with a hash in their name are not affected by a deploy.
