# Lock deploys

Lock a service when no new version of it may go live for a while: before a fair or a sale, during an investigation, or while you repair something by hand. The app keeps running. Open it from **Projects** in the menu, then your project and your service.

**You need:** to be signed in. An API token, the command line, a CI job and an AI client cannot lock a service or lift a lock.

**It takes** a minute.

## Lock a service, step by step

### 1. Open your project

In the menu, press **Projects** (1). Then press the name on the card of your project (2), here **shop**, and then your service.

![The page Your projects. Highlighted: 1, Projects in the menu; 2, the card of the project shop.](images/deploy-lock-1-open.webp)

### 2. Choose Lock deploys

Press the **⋯** button of the service's page (1), then **Lock deploys…** (2). An administrator also finds the button **Lock deploys…** under **Deploy** on the **General** tab.

![The top of the page of web with the menu open. Highlighted: 1, the ⋯ button; 2, Lock deploys.](images/deploy-lock-2-menu.webp)

### 3. Give a reason and confirm

Write in **Reason** (1) why the service is locked, in one line of at most 200 characters. Everybody who can see this app reads this, and so do AI clients you connected. Write no passwords. Press **Lock deploys** (2).

- Queued deploys and builds of the service are cancelled.
- A deploy that is already running finishes. The question links to its page, where you can cancel it.
- A build that is already running goes on, and its result is not deployed.

The page then says what was cancelled and what still runs.

![The question Lock deploys of shop/web. Highlighted: 1, the field Reason; 2, Lock deploys.](images/deploy-lock-3-dialog.webp)

### 4. Check that it says Locked

A banner under the heading says since when the service is locked, by whom and why (1). **Deploy**, **Redeploy** and **Build now** stay where they are but cannot be used (2). The lock is on as soon as you see the banner.

![The page of a locked service. Highlighted: 1, the banner Locked; 2, the unavailable Deploy button.](images/deploy-lock-4-locked.webp)

## What still works, and what is refused

| While a service is locked | |
|---|---|
| Restart, Stop, Start, a restart of the server | Work. A Start after its containers were lost would have to deploy: lift the lock first. |
| A rollback by an administrator | Works. The new version goes live and the lock stays on. |
| A rollback by a member, or by a token without the admin scope | Refused. |
| Deploy, Redeploy, Build now | Refused. |
| A push, a webhook, a CI job, an upload with `serverdock up` | Refused, and noted on the service's page. |
| An automatic update | Skipped. It goes on in its next window after you lift the lock. |
| A promotion to this service, a move to another server, an upgrade of the database, a switch to other data | Refused. |
| A restore of a backup in place | Works: the version stays the same. |
| Saving settings, variables or files | Saved. They run from the next deploy. |
| A Compose file or a template that deploys several services | Saves the settings and leaves this one as it is, and says so. |

## A push while it is locked

The page keeps a note: which commit arrived, on what day, and that it was not deployed. Nothing is deployed later by itself.

![The note that a push of a1b2c3d was not deployed, highlighted.](images/deploy-lock-5-push.webp)

After you lift the lock, press **Deploy** for the newest commit. For an app that a CI job sends, run the job again. The note goes once a new version is live.

## See which services are locked

The list of all services and the cards on a project's page show a lock and the word **Locked**. On **Projects**, press **List**.

![The list of services with the word Locked beside a service highlighted.](images/deploy-lock-6-list.webp)

## Lift the lock

### 5. Press Lift the lock

The button is in the banner. Read the question and press **Lift the lock**. Nothing is deployed now: new versions can go live again.

![The question before the lock is lifted, with Lift the lock highlighted.](images/deploy-lock-7-lift.webp)

## Who may do what

- An **administrator** locks a service and lifts any lock.
- A **member** locks a service and lifts a lock that a member set. What an administrator locked, a member reads: "An administrator locked this service; ask one to lift it."
- An **API token**, the command line, a CI job and an AI client cannot lock or lift. The command line ends with code 1 and says who locked the service and why; in a CI job it leaves out the name and the reason, because the log may be public.
- A change request that would deploy a locked service fails when you approve it.

## If something goes wrong

| What you see | What to do |
|---|---|
| **Deploy** does nothing and the banner says Locked | Lift the lock first. |
| You cannot lift the lock | An administrator set it. Ask one. |
| "The service's data is being switched, or it is being moved or adopted" when you lock | Wait until that work has ended, then lock it. |
| A push did not deploy | Look for the note on the service's page. Lift the lock, then deploy. |

## Good to know

- The lock is kept by a restart of ServerDock, Docker and the server, and by a restore of a backup that was made while it was on.
- A preview cannot be locked.
- ServerDock 0.3.0 and older do not open a database that knows about locks. To go back you need a backup you made before the update. After you restore it there is no lock, and pushes deploy again.
