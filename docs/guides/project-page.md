# The page of a project and of a service

A project holds the services that belong together, such as a website, its API and its database. Its page shows them as a picture or as a list, and each service has a page of its own. Open it from **Projects** in the menu.

**You need:** to be signed in, and a project with at least one service. Some buttons show only to an administrator.

**It takes** about 5 minutes.

## Look around, step by step

### 1. Open a project

In the menu, press **Projects** (1). Then press the name on the card of your project (2), here **shop**.

![The page Your projects. Highlighted: 1, Projects in the menu; 2, the card of the project shop.](images/project-page-1-open.webp)

### 2. Read the canvas

The project opens on the **Canvas** tab. Each service is a card with its state in words, such as **Running**, and its last deploy. A line between two cards means that one of them names the other in its variables.

Press the name on a card to open the page of that service (step 7).

![The canvas of the project shop: one card for each service, with lines between the services that use each other. The card of web is highlighted.](images/project-page-2-canvas.webp)

### 3. Move and zoom

- **Move a card** by dragging it, or with the arrow keys when the card has the focus (with Shift, further). The card's menu has **Move left**, **Move right**, **Move up** and **Move down** too.
- The place of a card is saved for everyone who can see the project.
- **Zoom** with the buttons (1), the `+`, `-` and `0` keys, a pinch, or Ctrl (⌘ on a Mac) and the scroll wheel. The square button, **Fit to screen**, shows every card.
- **Arrange** (2) places all the cards again. It asks first.

![The canvas with the controls at the bottom highlighted: 1, the zoom buttons; 2, Arrange.](images/project-page-3-zoom.webp)

### 4. Open the menu of a service

Press the **⋯** button of a card. A right click on the card, or the Menu key or Shift+F10, does the same. The menu deploys, restarts, stops and starts, opens logs, variables, the terminal and the networks, opens the website, and deletes. What it offers depends on the service and on what you may do.

Press **View logs**.

![The menu of the service web, opened from its card. View logs is highlighted.](images/project-page-4-menu.webp)

### 5. Work in the window over the canvas

Logs, variables and the terminal open in a window over the canvas. **Open full page** leads to the page itself. **Close** goes back to the canvas. Closing asks first when a terminal is running or a change is not saved.

![The window Logs of web over the canvas, with Open full page highlighted.](images/project-page-5-window.webp)

### 6. Add a service

Press **Create** (1), then choose what to add (2). **Application**, **Database** and **Compose** open in a window over the project. **Template (new project)** always makes a project of its own, so it does not add to this one. **Copy project** copies the whole project.

![The menu of the Create button. Highlighted: 1, Create; 2, Application.](images/project-page-6-create.webp)

### 7. Look at the page of a service

Press the name on the card of **web**. Its page has a row of tabs: **General**, **Domains**, **Deploys**, **Builds**, **Logs**, **Monitoring**, **Environment**, **Protection** and **Jobs**. Which of them show depends on the kind of service and on what you may do.

**General** shows what runs, then everything that is set up.

![The page of the service web with its five tabs highlighted.](images/project-page-7-tabs.webp)

### 8. Find a setting

As an administrator, scroll to **Filter settings** and type a word, such as `port`. Only the settings with those words stay. Empty the field to see all of them again.

![The field Filter settings with the word port, highlighted, and the card Public port below it.](images/project-page-8-filter.webp)

### 9. See the services as a list

Go back to the project and press **Grid** (1). It shows the same services as a list. Type in **Search services** (2), or choose the type and the order beside it. Use it on a small screen or with a screen reader, if you prefer it to the canvas.

![The Grid tab. Highlighted: 1, Grid; 2, the field Search services.](images/project-page-9-grid.webp)

### 10. See the previews

**Previews** holds the previews of pull requests of the project: a copy of the app for a change that is not merged yet. See [Previews of pull requests](previews.md).

![The Previews tab of the project, highlighted, with three previews.](images/project-page-10-previews.webp)

## The other tabs

| Tab | What it is for | Guide |
|---|---|---|
| **Variables** | Values that several services share | [Share variables between services](shared-variables.md) |
| **Networks** | Which services reach each other | [Networks](networks.md) |
| **Settings** | Title, description, environments, delete the project | [Project settings and environments](project-settings.md) |

## If something goes wrong

| What you see | What to do |
|---|---|
| **Project not found** | It may have been deleted. Press **Back to your projects**. |
| **Status unknown: could not load the project** | Press **Refresh** (the button with two arrows). |
| **The connections between the services could not be read** | The cards are right, only the lines are missing. Press **Refresh**. |
| No **Create** button | Only an administrator creates services. |
