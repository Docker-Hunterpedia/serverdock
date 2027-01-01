import { panel, press, memoryWarning } from './_helpers.mjs';

export default [
	['why-a-deploy-failed-card', '/services/monitoring/grafana/deploys/3', press('Ask your AI'), panel('Why it failed')],
	['why-a-deploy-failed-memory', '/services/shop/web/settings?part=resources', memoryWarning, panel('Resources')],
];
