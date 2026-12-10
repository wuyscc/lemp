export function load({ depends }) {
	depends('app:security');
	return { revision: {} };
}
