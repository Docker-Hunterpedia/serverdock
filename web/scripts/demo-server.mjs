// The server pages' sample answers, for the browser tests (e2e/) that fake the API with them. The data is in demo/.
import { createServerData } from '../demo/data-server.mjs';

export const SERVER_READS = createServerData({ ufw: process.env.DEMO_UFW === '1' });
