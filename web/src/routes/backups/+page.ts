export function load({ depends }) {
	depends('app:backups');
	return { revision: {} };
}
