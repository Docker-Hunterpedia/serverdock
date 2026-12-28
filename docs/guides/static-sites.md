# Static sites

A static site has no container of its own. ServerDock takes the finished files out of the build and serves them from its proxy, so the site uses no memory of its own.

## Make one

Under **New service**, choose **Static site** and say where the files are:

![The static site form, with the source of the files, the repository, the folder and the single-page app option.](images/static-sites-new.webp)

| Source | The folder is |
|---|---|
| A repository with a Dockerfile, or an image | a folder in the image, such as `/usr/share/nginx/html` |
| A repository without a Dockerfile | a folder of the repository, such as `public` |

ServerDock does not guess a framework. To build a site with Node or another tool, use a Dockerfile whose last stage holds the finished files.

An app cannot become a static site later, or the other way round. The folder and the setting below can change.

**Single-page app:** with this on, an unknown path without a file extension gets `index.html`. Otherwise the visitor gets your `404.html`, or a plain "not found".

## What a deploy does

The new files are unpacked beside the old ones, checked for an `index.html`, and then switched in one step. A failed deploy leaves the live site as it is. The state is **Published**, never "Running". A rollback publishes the files of the older version again.

- At most 50,000 files and folders, and 1 GiB. Links and special files are skipped, and the deploy page counts them.
- While it publishes, a site can need twice its size on the disk.
- Files whose name begins with a dot are not served, except `/.well-known/`. A folder is never listed.

Domains, HTTPS, logins, redirects and app protection work as for every app. Restart, jobs, workers, volumes, extra TCP and UDP ports and live output do not exist for a static site. It runs on the panel's own server only.

## Behind a CDN

Files other than HTML carry no `Cache-Control` unless the site has logins or limits who may visit. Cloudflare keeps many file types by default, so it can go on serving an old file after a deploy, and also after you switch protection on. Purge its cache after either. Files with a hash in their name are not affected by a deploy.
