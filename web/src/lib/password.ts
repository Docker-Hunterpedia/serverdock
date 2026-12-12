// What the setup form tells about a password. It measures only what the server enforces (plan 0025 D8): at least 12
// characters, different from the username, at most 256 bytes. No dictionary and no dependency.
export type Strength = { segments: 0 | 1 | 2 | 3 | 4; word: string; count: number; rules: { text: string; met: boolean }[] };

export function passwordStrength(password: string, username: string): Strength {
	const count = [...password].length;
	const segments = count === 0 ? 0 : count < 12 ? 1 : count < 16 ? 2 : count < 20 ? 3 : 4;
	const word = count === 0 ? '' : count < 12 ? 'Too short' : count < 20 ? 'Long enough' : 'Longer';
	const same = username.trim() !== '' && password.toLowerCase() === username.trim().toLowerCase();
	return {
		segments: segments as Strength['segments'],
		word,
		count,
		rules: [
			{ text: 'At least 12 characters', met: count >= 12 },
			{ text: 'Different from the username', met: count > 0 && !same }
		]
	};
}
