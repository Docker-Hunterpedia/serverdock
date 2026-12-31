# Environments: staging, production, and moving a version between them

A project can have standing environments, such as `staging`, beside its production. Each has its own variables, secrets, config files, domains, volumes, databases and private network. You try a version in one and then promote that exact image to the next.

An environment is a project of its own, with its own name (usually `shop-staging` for `shop`). The API, the CLI and container names use that name. There is one level only: an environment cannot have environments.

**Nothing is inherited.** A variable you change in production does not change in staging. Use **Compare** to see what differs.

## Where to find it

The button with the environment's name, on an app's page, on a database's page and under a project on **Services**, lists the project's environments. Choosing one opens the same app there, or that environment's list when it has no app of that name. Production is marked **Default**.

![The environments of a project: production and staging side by side, what runs in each, and a comparison of variables and files.](images/environments-list.webp)

Open **Services** and choose **Environments** under a project. The page shows what runs in each environment, side by side.

## Add an environment

Choose **Add an environment…** (**New environment** in the switcher leads to the project's settings, with **Copy production into a new environment**), give it a name (1 to 20 lowercase letters, digits or `-`; `production`, `preview` and `pr-<number>` are reserved) and choose whether to copy the secret values or only list their names.

- The new project is `<project>-<name>`. If that is over 30 characters, you are asked for a name.
- **Nothing is deployed.** Set what is missing, then deploy each service.
- Not copied: data, domains, public ports, host folders, webhooks, visitor logins and histories. Jobs and automatic deploys are switched off. Databases start empty, with new passwords.
- Alert channels that list the production project also get the new environment's alerts. The result page says which.

## Use a project you already have

Under **Use an existing project as an environment**, choose a project (for example an earlier clone) and name the environment. Nothing in it is copied or stopped. To let it stand alone again, run the API action `environments.set` with an empty `of`.

An existing project on another server can be an environment, but a version cannot be promoted from one server to another.

**Clone as a separate project** is different: it makes an independent copy that is not an environment.

## `SD_ENV`

Every container gets `SD_ENV`: `production`, or the environment's name. A service's **Environment** tab shows the value.

After a project changes its place, **running containers keep the old value until their next deploy**, while a scheduled job or one-off command gets the new value at its next run. Redeploy the apps so that both agree.

**Older agents.** An environment other than production needs the new agent on that server. Until it is upgraded, ServerDock refuses with the reason and changes nothing. Production works with every agent.

## Promote a version

On the environments page choose **Promote to production…** beside a service. On a service's **Deploys** tab, **Promote this version** sends it to any service on the same server; in an environment, the production service of the same name is chosen already.

Promoting deploys the exact image the source runs. Nothing is built or pulled again. The target keeps its own variables, files, limits, volumes and domains, and its health check decides whether the new version takes over. The confirmation names the variables and config files the target lacks. If another version has gone live on the source since you were asked, nothing is promoted and you are asked again. Databases are not promoted.

"Queued" is not "live": follow the deploy to see how it ends.

### When it needs an administrator

If ServerDock cannot show that the image is the same program as the target's, it says why, and only an administrator can go on, by confirming that the program may be replaced. Automatic updates of the target are then turned off.

- A pulled image is the same program when it comes from the same image repository as the target's.
- An image built by ServerDock is the same program when a service of the same name, in an environment of the same project, built it from the repository, Dockerfile and folder the target has **now**.
- So someone who is not an administrator (for example an API token with write scope) cannot promote after the target's repository, Dockerfile or folder changed, or with a build made before this version of ServerDock or whose build record is gone (the newest 50 builds of a service are kept). **Build again**, then promote.
- Saving a git source, or changing only its branch, changes nothing here.

### Rolling back

Someone who is not an administrator cannot roll back to a version that ran with other environment variables or config files than the service has now, or that listens on another container port while the service has a public port or a domain.

The program has a rule too. Rolling back to the service's **own** earlier build is refused to them only if the service's repository has changed since. Rolling back to a version that was **promoted** to it follows the promote rule above, so a changed source or a pruned build record can make it a matter for an administrator.

## Delete an environment

Choose **Delete this environment…**, type the project's name and confirm. Volumes are kept unless you tick the box; the dialog lists them, and if a service has others by then nothing is deleted and you are asked again. Databases are deleted last. Production is not deleted this way.

- The delete is queued; services leave the page as each one finishes. Use **Refresh**.
- If it stops halfway, the message lists what was queued. Delete again for the rest; what is already being deleted is left alone.
- The environment goes with its last service. A service created in that project name again makes a project that stands alone, with `SD_ENV=production`.
- An alert channel that lists **only** the deleted project or its apps gets only the alerts about the server afterwards. The dialog names such channels.

### If production was deleted

Its environments stay. Nothing can be promoted to it or added until it exists again: create a service in the project of that name, or clone an environment to that name. Both make it production again.

## From a terminal

```
serverdock app envs shop
serverdock app promote shop-staging/web
serverdock app promote shop-staging/web --to shop/web
```

`app promote` takes whatever the source runs when the command arrives. A script that must promote one version only can run `app call services.promote` with `"deploy"` set to that deploy's number.

`app promote` does not confirm that a program may be replaced. It prints the `app call` command an administrator can run to do that.
