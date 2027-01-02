# Project settings and environments

The **Settings** tab of a project holds its title and description, its environments, and the button that deletes it. An environment is a separate copy of the project, such as staging, for trying a version first. Open the tab from **Projects** in the menu, then your project.

**You need:** to be signed in, and an administrator to change anything. A member can read the title, the description and the list of environments.

**It takes** a few minutes.

## Open the settings, step by step

### 1. Open your project

In the menu, press **Projects** (1). Then press the name on the card of your project (2), here **shop**.

![The page Your projects. Highlighted: 1, Projects in the menu; 2, the card of the project shop.](images/project-settings-1-open.webp)

### 2. Open the Settings tab

Press **Settings**, the last tab of the project.

![The project page with the Settings tab highlighted.](images/project-settings-2-tab.webp)

## Title and description

### 3. Change the words and save

Write a **Title (only a label)** (1) and a **Description** (2), then press **Save changes** (3). The page says **Saved.** The title has at most 60 characters and the description at most 500.

Both are labels. The **address name** of the project, shown above them, is used in addresses and by other services, so it cannot be changed.

![The card General. Highlighted: 1, Title; 2, Description; 3, Save changes.](images/project-settings-3-title.webp)

## Environments

The **Environments** card lists production and the other environments.

### 4. Add an empty environment

Press **New environment**.

![The card Environments with the button New environment highlighted.](images/project-settings-4-new.webp)

### 5. Name it

Write the **Environment name** (1), for example `staging` or `test`: 1 to 20 lowercase letters, digits or `-`, starting with a letter and not ending in `-`. `production`, `preview` and `pr-<number>` are reserved. Press **Create environment** (2).

It starts with no services. Open it from the card (its **⋯** menu, **Open**) and use **Create**.

![The window New empty environment. Highlighted: 1, Environment name with staging; 2, Create environment.](images/project-settings-5-name.webp)

### 6. Or copy production

To copy the services too, press **Copy production into a new environment** below the list. [Add staging and other environments](environments.md) takes you through it.

![The card Environments with the link Copy production into a new environment highlighted.](images/project-settings-6-copy.webp)

## Rename or delete an environment

### 7. Open the menu of the environment

Press the **⋯** button beside it. Choose **Rename** (1) or **Delete** (2). Production has only one thing to do, so it has the button **Open** instead.

![The menu of the environment staging. Highlighted: 1, Rename; 2, Delete.](images/project-settings-7-menu.webp)

### 8. Rename it

Write the new name (1) and press **Rename** (2). The project behind the environment keeps its own name. Its apps get the new `SD_ENV` value at their next deploy. `SD_ENV` is a variable that tells an app which environment it runs in.

![The window Rename staging. Highlighted: 1, Environment name with test; 2, Rename.](images/project-settings-8-rename.webp)

### 9. Delete it

**Delete** is for an environment that has no services. Press the button with its name to confirm. Its variables go with it.

An environment with services shows **Delete with its services** instead. That leads to the Environments page: see [Delete an environment](environments.md#delete-an-environment).

![The question Delete the staging environment, with the button Delete shop-staging highlighted.](images/project-settings-9-remove.webp)

## Delete a project

Delete the other environments first, and turn previews off.

### 10. Press Delete project

The button is at the bottom of the tab, in the card **Danger zone**. While the project still has other environments, it cannot be pressed, and the line above it says why.

![The red card Danger zone with the button Delete project highlighted.](images/project-settings-10-delete.webp)

### 11. Read what goes, then confirm

A window lists the services, their domains and volumes, and the shared variables. Volumes (the folders that hold an app's data) are kept unless you tick **Also delete volumes** (1). Then type the project name (2) and press **Delete** with the name (3).

If ServerDock made DNS records for the domains, **Keep DNS records** leaves them at Cloudflare.

![The window Delete the project shop. Highlighted: 1, Also delete volumes; 2, the field with shop typed; 3, Delete shop.](images/project-settings-11-confirm.webp)

Server folders and backups stored elsewhere are kept.

The server queues every delete at once, apps before databases, so you can leave the page. The project goes with its last service. If a service is still there later, open it to see why, then choose **Delete project** again.

A project cannot be deleted while an app of another project still runs with its shared variables.

## If something goes wrong

| What you see | What to do |
|---|---|
| **Delete its other environments first.** | Delete them in the list above, then press **Delete project**. |
| **This is an environment of …: delete it in the list above.** | You opened an environment. Delete it in the **Environments** card. |
| **Nothing was changed** or **Nothing was deleted**, with a reason | Read the reason, fix it and try again. |
| **The environments could not be loaded** | Reload the page. |
