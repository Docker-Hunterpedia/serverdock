// Preview only (3D, database health).
export type Engine = 'postgres' | 'mysql' | 'redis';
export type Finding = { tone: 'ok' | 'warn' | 'info'; word: string; what: string; do?: string };
export type Slow = { q: string; app: string; times: string; avg: string; worst: string };

export const ENGINES: Record<Engine, { label: string; db: string; figures: [string, string, string][]; used: number; max: number; meter: string; findings: Finding[]; slow: Slow[] }> = {
	postgres: {
		label: 'Postgres',
		db: 'shop / db',
		figures: [['Size', '2.4 GB', 'on disk'], ['Cache hit', '99.1%', 'read from memory'], ['Longest query', '4 min 12 s', 'running now']],
		used: 82,
		max: 100,
		meter: 'Connections',
		findings: [
			{ tone: 'warn', word: 'Attention', what: '82 of 100 connections are used. At 100, your app gets errors.', do: 'Turn on the connection pooler for this database.' },
			{ tone: 'warn', word: 'Attention', what: 'One query has been running for 4 minutes. It may be holding others back.', do: 'Ask who started it. A report or an export is the usual cause.' },
			{ tone: 'ok', word: 'Fine', what: 'Almost everything is read from memory, not from disk.' }
		],
		slow: [
			{ q: "SELECT * FROM orders WHERE customer_email = 'kim@example.com' ORDER BY created_at DESC", app: 'shop', times: '1,204', avg: '820 ms', worst: '4.1 s' },
			{ q: "SELECT count(*) FROM events WHERE kind = 'visit'", app: 'shop', times: '96', avg: '2.3 s', worst: '5.8 s' }
		]
	},
	mysql: {
		label: 'MySQL',
		db: 'blog / db',
		figures: [['Size', '640 MB', 'on disk'], ['Cache hit', '97.4%', 'read from memory'], ['Longest query', '2 s', 'running now']],
		used: 11,
		max: 151,
		meter: 'Connections',
		findings: [
			{ tone: 'ok', word: 'Fine', what: '11 of 151 connections are used.' },
			{ tone: 'info', word: 'Tip', what: 'The slow query log is off, so slow queries are not recorded.', do: 'Turn it on. It needs no restart.' }
		],
		slow: [{ q: "SELECT * FROM posts WHERE body LIKE '%holiday%'", app: 'blog', times: '48', avg: '12.4 s', worst: '19 s' }]
	},
	redis: {
		label: 'Redis',
		db: 'internal / cache',
		figures: [['Keys', '18,420', 'stored now'], ['Found in cache', '91%', 'of lookups'], ['Slow commands', '2', 'over 10 ms']],
		used: 228,
		max: 256,
		meter: 'Memory (MB)',
		findings: [
			{ tone: 'warn', word: 'Attention', what: 'Memory is 89% full. When it is full, Redis refuses writes or drops keys, depending on its setting.', do: 'Give it more memory, or set an end time on keys you do not need for long.' },
			{ tone: 'info', word: 'Tip', what: 'One command reads every key at once and stops all others while it runs.', do: 'Use SCAN in your app instead of KEYS.' }
		],
		slow: [
			{ q: 'KEYS session:*', app: 'internal', times: '12', avg: '38 ms', worst: '71 ms' },
			{ q: 'HGETALL cart:5521', app: 'internal', times: '3', avg: '11 ms', worst: '14 ms' }
		]
	}
};
