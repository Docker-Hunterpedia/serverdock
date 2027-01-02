# Environments: staging, production, and moving a version between them

A project can have standing environments, such as `staging`, beside its production. Production is what your visitors use; staging is where you try a new version first, and then promote that exact image to production. Find them from **Projects** in the menu, then your project and the button with the environment's name at the top.

Each environment has its own variables, secrets, config files, domains, volumes, databases and private network. An environment is a project of its own, with its own name (usually `shop-staging` for `shop`). The API, the CLI and container names use that name. There is one level only: an environment cannot have environments.

**Nothing is inherited.** A variable you change in production does not change in staging. Use **Compare** to see what differs.

**You need:** an administrator to add, adopt or delete an environment, and a project with a deployed service.

**It takes** about 15 minutes, plus the deploys.

## Add an environment, step by step

### 1. Open your project

In the menu, press **Projects** (1). Then press the name on the card of your project (2), here **shop**.

![The page Your projects. Highlighted: 1, Projects in the menu; 2, the card of the project shop.](images/environments-1-open.webp)

### 2. Open the environments page

At the top, press the button that says **production** (1), then **Compare and promote** (2). On a phone the button is under the page's title.

![The menu of the environment button, on the page of the project shop. Highlighted: 1, the button production; 2, Compare and promote.](images/environments-2-switcher.webp)

The list of services has the same way in: on **Projects**, press the **List** button, then **Environments** under a project.

### 3. Press Add an environment…

The page shows what runs in each environment, side by side. Now there is only production.

![The page Environments of shop with the button Add an environment highlighted.](images/environments-3-add.webp)

### 4. Name it and choose about the secrets

1. Press **staging**, **dev** or **test**, or write a **Name of the environment** (1): 1 to 20 lowercase letters, digits or `-`, starting with a letter and not ending in `-`. `production`, `preview` and `pr-<number>` are reserved.
2. Under **Secret variables and files** (2), keep **Leave them out and list their names, recommended**, or choose **Copy them**. With a copy, staging uses the same accounts as production, such as its mail or payment service.
3. Press **Add environment…** (3).

![The form New environment. Highlighted: 1, Name of the environment with staging; 2, Secret variables and files; 3, Add environment.](images/environments-4-form.webp)

The new project is `<project>-<name>`. If that is over 30 characters, you are asked for a name. With more than one environment, **Copy from** says which one is copied.

If a project variable would connect the new environment to production's database, the page names it and asks you to tick that this is what you want.

### 5. Read what was left out

**Nothing is deployed.** Set what is missing, then deploy each service. Press **See the environments**.

![The result shop-staging was created, with a note for each service and the link See the environments highlighted.](images/environments-5-created.webp)

- Not copied: data, domains, public ports, host folders, webhooks, visitor logins and histories. Jobs and automatic deploys are switched off. Databases start empty, with new passwords.
- Alert channels that list the production project also get the new environment's alerts. The result page says which.

### 6. Go from one environment to another

Press the environment's button and choose **staging**. On the page of an app or a database, the same app opens there, or that environment's project when it has no app of that name. Production is marked **Default**.

![The menu of the environment button with staging highlighted.](images/environments-6-choose.webp)

### 7. Check what the app is told

Every container gets `SD_ENV`, a variable with the value `production` or the environment's name. On a service, open the **Environment** tab and press **Set by ServerDock**.

![The list Set by ServerDock, with SD_ENV highlighted and the value staging.](images/environments-7-sd-env.webp)

## Promote a version

Deploy the services of staging and try them. Then bring the version to production.

### 8. Choose the version

On the environments page, press **Promote to production…** beside the service.

![The table What runs where, with production and staging side by side. Promote to production is highlighted beside web.](images/environments-8-side.webp)

### 9. Compare the two first

Under **Compare variables and files**, choose two environments and press **Compare** (1). The result (2) names the services, variables and config files that only one of them has. Values are never compared or shown.

![The card Compare variables and files. Highlighted: 1, Compare; 2, the result.](images/environments-9-compare.webp)

### 10. Confirm

Read the question. It names the image, and warns about variables and config files that the target lacks. Press **Promote**.

![The question Promote to shop/web, with a warning about a missing variable. The button Promote is highlighted.](images/environments-10-confirm.webp)

Promoting deploys the exact image the source runs. Nothing is built or pulled again. The target keeps its own variables, files, limits, volumes and domains, and its health check decides whether the new version takes over. If another version has gone live on the source since you were asked, nothing is promoted and you are asked again. Databases are not promoted.

### 11. Follow the deploy

"Queued" is not "live": press **Follow deploy** to see how it ends.

![The environments page after a promote, with the link Follow deploy highlighted.](images/environments-11-queued.webp)

### Promote from a service's page

A service's **Deploys** tab has the card **Promote this version**. It sends the version to any service on the same server. In an environment, the production service of the same name is chosen already (1). Press **Promote…** (2).

![The card Promote this version. Highlighted: 1, Promote to, with shop/web; 2, Promote.](images/environments-12-deploys.webp)

### When it needs an administrator

If ServerDock cannot show that the image is the same program as the target's, it says why, and only an administrator can go on, by confirming with **Replace and deploy** that the program may be replaced. Automatic updates of the target are then turned off.

![The question Replace the program of shop/web, with the reason and the button Replace and deploy highlighted.](images/environments-13-replace.webp)

- A pulled image is the same program when it comes from the same image repository as the target's.
- An image built by ServerDock is the same program when a service of the same name, in an environment of the same project, built it from the repository, Dockerfile and folder the target has **now**.
- So someone who is not an administrator (for example an API token with write scope) cannot promote after the target's repository, Dockerfile or folder changed, or with a build made before this version of ServerDock or whose build record is gone (the newest 50 builds of a service are kept). **Build again**, then promote.
- Saving a git source, or changing only its branch, changes nothing here.

### Rolling back

Someone who is not an administrator cannot roll back to a version that ran with other environment variables or config files than the service has now, or that listens on another container port while the service has a public port or a domain.

The program has a rule too. Rolling back to the service's **own** earlier build is refused to them only if the service's repository has changed since. Rolling back to a version that was **promoted** to it follows the promote rule above, so a changed source or a pruned build record can make it a matter for an administrator.

## Use a project you already have

On the environments page, under **Use an existing project as an environment**:

1. Choose the **Project** (1), for example an earlier clone.
2. Write the **Name of the environment** (2).
3. Press **Use as environment…** (3) and confirm.

![The card Use an existing project as an environment. Highlighted: 1, Project; 2, Name of the environment; 3, Use as environment.](images/environments-14-adopt.webp)

Nothing in it is copied or stopped. To let it stand alone again, run the API action `environments.set` with an empty `of`. An existing project on another server can be an environment, but a version cannot be promoted from one server to another.

**Clone as a separate project** is different: it makes an independent copy that is not an environment.

## Delete an environment

1. At the bottom of the environments page, under **Delete an environment**, press **Delete this environment…**.

   ![The card Delete an environment with the button Delete this environment highlighted.](images/environments-15-delete.webp)

2. Read what goes, type the project's name and press **Delete** with that name. Volumes are kept unless you tick **Also delete their volumes and data**.

   ![The question Delete the staging environment, with the field where the name shop-staging is typed highlighted.](images/environments-16-delete-confirm.webp)

- The window lists the volumes, and if a service has others by then nothing is deleted and you are asked again. Databases are deleted last. Production is not deleted this way.
- The delete is queued; services leave the page as each one finishes. Use **Refresh** (the button with two arrows).
- If it stops halfway, the message lists what was queued. Delete again for the rest; what is already being deleted is left alone.
- The environment goes with its last service. A service created in that project name again makes a project that stands alone, with `SD_ENV=production`.
- An alert channel that lists **only** the deleted project or its apps gets only the alerts about the server afterwards. The window names such channels.

### If production was deleted

Its environments stay. Nothing can be promoted to it or added until it exists again: create a service in the project of that name, or clone an environment to that name. Both make it production again.

## If something goes wrong

| What you see | What to do |
|---|---|
| … **was not added** or **was not cloned** | Read the line above the form and fix the field it names. |
| … **runs on … and production on …: a version can be promoted on one server only.** | Promote within one server. |
| **Promoting to production needs an administrator: that app uses a folder of the server.** | Ask an administrator. |
| **Status unknown: could not load the environments.** | Press **Refresh**. |
| A refusal that says the server's agent is too old | An environment other than production needs the new agent on that server. Upgrade it. ServerDock changes nothing until then. Production works with every agent. |

## Good to know

After a project changes its place, **running containers keep the old `SD_ENV` until their next deploy**, while a scheduled job or one-off command gets the new value at its next run. Redeploy the apps so that both agree.

## From a terminal

```
serverdock app envs shop
serverdock app promote shop-staging/web
serverdock app promote shop-staging/web --to shop/web
```

`app promote` takes whatever the source runs when the command arrives. A script that must promote one version only can run `app call services.promote` with `"deploy"` set to that deploy's number.

`app promote` does not confirm that a program may be replaced. It prints the `app call` command an administrator can run to do that.
