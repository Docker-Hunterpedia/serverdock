# Project settings and environments

Open a project on **Projects**, then the **Settings** tab.

## Title and description

![The settings of a project: its title, description and environments.](images/project-settings.webp)

A **title** and a **description** are labels. The **address name** of the project is used in addresses and by other services, so it cannot be changed.

## Environments

The **Environments** card lists production and the other environments, such as staging.

- **New environment** adds one with no services. Then open it and use **Create**.
- **Copy production into a new environment** copies the services too. See [Add staging and other environments](environments.md).
- **Rename** changes the name of an environment. Its apps get the new `SD_ENV` at their next deploy.
- **Delete** removes an environment that has no services. One with services is deleted on the environments page.

## Delete a project

**Delete project** removes its services, one at a time, apps before databases, and its shared variables. A list shows what goes, and you type the project name. Volumes are kept unless you tick **Also delete volumes**. Server folders and backups stored elsewhere are kept.

Delete the other environments first, and turn previews off. If one service cannot be deleted, the delete stops there and the page says what is left. Stay on the page until it is done.
