import assert from 'node:assert/strict';
import { test } from 'node:test';
import { containerUse, projectUse } from '../src/lib/usage.ts';

const top = {
	collected: true,
	mem_total_bytes: 1000,
	items: [{ service: 'a/web', cpu_pct: 1.5, mem_bytes: 100 }, { service: 'a/db', mem_bytes: 50 }, { service: 'b/x' }],
	containers: [{ id: 'c1', cpu_pct: 0, mem_bytes: 60, mem_limit_bytes: 120 }, { id: 'c2', mem_bytes: 60 }]
};

test('a project adds what its services use, and an unread figure is not a zero', () => {
	assert.deepEqual(projectUse(top, ['a/web', 'a/db']), { cpu: 1.5, mem: 150, of: 1000 });
	assert.equal(projectUse(top, ['a/db']).cpu, undefined);
	assert.equal(projectUse(top, ['b/x']), undefined);
	assert.equal(projectUse(undefined, ['a/web']), undefined);
});

test('a container is measured against its limit, else the server; others are not measured', () => {
	assert.deepEqual(containerUse(top, 'c1'), { cpu: 0, mem: 60, of: 120, limit: true });
	assert.deepEqual(containerUse(top, 'c2'), { cpu: undefined, mem: 60, of: 1000, limit: false });
	assert.equal(containerUse(top, 'foreign'), undefined);
});
