# Share variables between services

A variable is a setting that an app reads when it starts, such as a database address or an API key. A shared variable is set once and used by many services. Open a project on **Projects** in the menu, then the **Variables** tab.

- **Project variables** are the same in every environment.
- **Environment variables** belong to one environment, such as production or staging.

**You need:** to be signed in as an administrator, a project with a service, and your authenticator app to see values.

**It takes** about 5 minutes.

## Add and use one

### 1. Open your project

In the menu, press **Projects** (1). Then press the name on the card of your project (2), here **shop**.

![The page Your projects. Highlighted: 1, Projects in the menu; 2, the card of the project shop.](images/shared-variables-1-open.webp)

### 2. Open the Variables tab

Press **Variables**. You see both sets, with the services that use each variable. Values are hidden.

![The Variables tab, highlighted, with project variables and environment variables.](images/shared-variables-2-tab.webp)

### 3. Press Add variable

![The top of the Variables tab with the button Add variable highlighted.](images/shared-variables-3-add.webp)

### 4. Fill in the window

1. In **Where** (1), choose **This environment** or **The whole project**.
2. Give a **Name** (2): letters, digits and underscores, not starting with a digit.
3. Give a **Value**. It is kept encrypted and hidden. A value under 8 characters works, but it is not hidden in logs. Use longer values for secrets.
4. Press **Save variable** (3).

![The window Add variable. Highlighted: 1, Where; 2, Name, with SMTP_HOST; 3, Save variable.](images/shared-variables-4-form.webp)

Nothing runs with it yet. A service must first refer to it and be deployed.

### 5. Copy the reference

A reference is the text that stands for the variable: `${{project.NAME}}` for a project variable, `${{environment.NAME}}` for an environment variable. Press the **⋯** button of the variable, then **Copy reference**.

![The menu of the variable MAIL_API_KEY with Copy reference highlighted.](images/shared-variables-5-copy.webp)

### 6. Write it in the service

Open the service and its **Environment** tab. In a line `NAME=value`, paste the reference as the value (1), then press **Save variables** (2). The eye button at the top of the card shows or hides the values you type.

A reference can be part of a longer value, such as `postgres://app:${{project.DB_PASSWORD}}@db:5432/shop`. Write `$${{...}}` for the text itself. In a Compose file, write two dollar signs.

![The variables of the service web. Highlighted: 1, the text with a line MAIL_API_KEY that holds a reference; 2, Save variables.](images/shared-variables-6-write.webp)

Only a signed-in administrator adds or changes a reference. API tokens cannot. Managed databases and previews do not read shared variables.

### 7. Deploy the service

Press **Deploy now**. A deploy starts the app again with the new values. It is done when the deploy has succeeded.

![The line Not applied yet with the button Deploy now highlighted.](images/shared-variables-7-deploy.webp)

## After you change a value

A running service keeps its old values until it is deployed.

1. The **Variables** tab names the services that run with older values. Press **Deploy** and the number of services.

   ![A warning that api and worker run with older values, with the button Deploy 2 services highlighted.](images/shared-variables-8-stale.webp)

2. Read the question and press **Deploy**.

   ![The question Deploy 2 services, with the button Deploy highlighted.](images/shared-variables-9-stale-confirm.webp)

A stopped service is not deployed. A service that uses the value in its build is built again, and stays listed until it is. One built from an upload is not: run `serverdock up` in its folder again. That button deploys only the services of the environment you are on; others are listed with a link.

## See and edit values

1. Values are hidden. Press **Reveal values** (1). **Edit as .env** (2) is for editing a whole set at once.

   ![The card Environment variables. Highlighted: 1, Reveal values; 2, Edit as .env.](images/shared-variables-10-reveal.webp)

2. Type the 6-digit code of your authenticator app (1), then press **Show values** (2).

   ![The window Show the values. Highlighted: 1, the six boxes of the code; 2, Show values.](images/shared-variables-11-code.webp)

3. The values of that set stay on the page until you press **Hide values** or leave.

   ![The values are shown, with the button Hide values highlighted.](images/shared-variables-12-shown.webp)

4. **Edit as .env** asks for the code too, then shows the set as text, one `NAME=value` on each line. Change it and press **Save variables**. A line you remove deletes its variable.

   ![The window Edit environment variables with its lines, and Save variables highlighted.](images/shared-variables-13-env.webp)

To change or delete one variable, use **Change value** or **Delete** in its **⋯** menu. The question before a delete names the services that use it: their next deploy fails until you change them.

## If something goes wrong

| What you see | What to do |
|---|---|
| **Use letters, digits and underscores, not starting with a digit.** | Change the name. |
| … **is already there.** | The set has a variable with this name. Use **Change value**. |
| **The variables were changed since you opened them; reload** | Somebody saved first. Save again, or reload the page. |
| **Not queued.** with a reason | That service was not deployed. Read the reason. |
