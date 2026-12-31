import assert from 'node:assert/strict';
import { test } from 'node:test';
import { liveWords, memoryWarning, partlyBack, restartNews, severalMark, shapeWords } from '../src/lib/processes.ts';

const at = (name, state, visitors) => ({ name, process: name.split('.')[0], number: +name.split('.')[1], state, visitors });
const all = [at('web.1', 'running'), at('web.2', 'running'), at('worker.1', 'running')];
const workerDown = [at('web.1', 'running'), at('web.2', 'running'), at('worker.1', 'missing')];
const webDown = [at('web.1', 'exited'), at('worker.1', 'running')];

test('the badge: the usual word when all run or there is one container, else a count, and web down is named', () => {
	assert.equal(severalMark(undefined), undefined);
	assert.equal(severalMark(all), undefined);
	for (const state of ['starting', 'start_failed']) assert.equal(severalMark(workerDown, false, state), undefined);
	assert.equal(severalMark(workerDown).word, '2 of 3 running');
	assert.equal(severalMark(webDown).word, 'Web is down, worker running');
	assert.equal(severalMark([at('web.1', 'exited'), at('web.2', 'missing')]).word, 'Exited');
});

test('the saved set and the running set are said in the same words', () => {
	assert.equal(shapeWords({}), 'web × 1');
	assert.equal(shapeWords({ replicas: 3, processes: [{ name: 'worker', replicas: 1 }] }), 'web × 3, worker × 1');
	assert.equal(liveWords(all), 'web × 2, worker × 1');
});

test('a previous version that came back in part is a warning only while a web copy runs', () => {
	assert.match(partlyBack(workerDown), /Not running: worker\.1\. Visitors are still served\./);
	assert.equal(partlyBack(webDown), undefined);
	assert.equal(partlyBack(undefined), undefined);
});

test('a refresh says how far a restart is, how it ended, and nothing otherwise', () => {
	const running = { restart: { container: 2, of: 4 } };
	assert.equal(restartNews(undefined, running), ' Restart: container 2 of 4.');
	// Containers that run are not a restart that worked: without the server's record nothing is claimed.
	assert.equal(restartNews(running, { instances: all }), ' The restart is no longer running. 3 of 3 containers run. This page does not know whether every one was restarted; see Recent activity.');
	assert.equal(restartNews(running, { instances: all, last_restart: { state: 'succeeded' } }), ' The restart is over and succeeded. 3 of 3 containers run.');
	assert.equal(restartNews(running, { instances: workerDown, last_restart: { state: 'failed', reason: 'not healthy.' } }), ' The restart failed: not healthy. 2 of 3 containers run. Not running: worker.1.');
	assert.equal(restartNews(running, { last_restart: { state: 'cancelled' } }), ' The restart was cancelled.');
	assert.equal(restartNews({}, { instances: workerDown }), '');
});

test('the memory sum warns only for several containers that do not fit', () => {
	assert.equal(memoryWarning({ memory_mb: 4000 }, 1000), '');
	assert.equal(memoryWarning({ replicas: 2, memory_mb: 200 }, 1000), '');
	assert.match(memoryWarning({ replicas: 3, memory_mb: 200 }, 1000), /600 MB, 1200 MB while a blue-green deploy/);
	assert.equal(memoryWarning({ replicas: 3, memory_mb: 200, effective_strategy: 'stop_first' }, 1000), '');
	assert.match(memoryWarning({ replicas: 2, memory_mb: 600, processes: [{ name: 'w', replicas: 1 }], effective_strategy: 'stop_first' }, 1000), /3 containers add up to 1200 MB/);
});
