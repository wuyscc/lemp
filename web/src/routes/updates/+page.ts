export function load({ depends }) {
	depends('app:updates');
	return { revision: {} };
}
