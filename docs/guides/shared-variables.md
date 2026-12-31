# Share variables between services

A shared variable is set once and used by many services. Open a project on **Projects**, then the **Variables** tab.

![The Variables tab: project variables and environment variables, with the services that use each.](images/shared-variables.webp)

- **Project variables** are the same in every environment.
- **Environment variables** belong to one environment.

## Add and use one

1. Choose **Add variable**, pick where it lives, and give a name and a value.
2. In a service's variables, write `${{project.NAME}}` or `${{environment.NAME}}` in a value. The menu of a variable has **Copy reference**.
3. Deploy the service.

A reference can be part of a longer value, such as `postgres://app:${{project.DB_PASSWORD}}@db:5432/shop`. Write `$${{...}}` for the text itself. In a Compose file, write two dollar signs.

Only a signed-in administrator adds or changes a reference. API tokens cannot. Managed databases and previews do not read shared variables.

## After a change

A running service keeps its old values until it is deployed. The tab says which ones, and **Deploy services** deploys them. A stopped service is not deployed. A service that uses the value in its build is built again, and stays listed until it is. **Deploy services** deploys only the services of the environment you are on; others are listed with a link.

## See and edit values

Values are hidden. **Reveal values** asks for a code from your authenticator app. **Edit as .env** shows one set as text; a line you remove deletes its variable.

A value under 8 characters works, but it is not hidden in logs. Use longer values for secrets.
