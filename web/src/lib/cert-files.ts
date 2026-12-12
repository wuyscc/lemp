// Client-side checks for a certificate or key file attached to the upload
// dialog. The server re-validates everything (chain order, hostname, expiry,
// key pair); these only keep the wrong kind of file out of the form.

export type CertFileKind = 'cert' | 'key';

export const CERT_EXTENSIONS: Record<CertFileKind, string[]> = {
	cert: ['.pem', '.crt', '.cer'],
	key: ['.pem', '.key']
};
const MAX_BYTES: Record<CertFileKind, number> = { cert: 32 << 10, key: 16 << 10 };

const BEGIN = /-----BEGIN ([A-Z0-9 ]+)-----/g;

/** The accept attribute for the file input. */
export const certAccept = (kind: CertFileKind) => CERT_EXTENSIONS[kind].join(',');

/**
 * '' when the file may be loaded into the form, otherwise why not. text is the
 * file read as UTF-8; a file with NUL or other control bytes (a binary or an
 * executable) is refused before any PEM check.
 */
export function checkCertFile(kind: CertFileKind, name: string, size: number, text: string): string {
	const lower = name.toLowerCase();
	const ext = lower.includes('.') ? lower.slice(lower.lastIndexOf('.')) : '';
	const noun = kind === 'cert' ? 'certificate' : 'private key';
	if (!CERT_EXTENSIONS[kind].includes(ext)) return `A ${noun} file must be ${CERT_EXTENSIONS[kind].join(', ')}.`;
	if (/\.[a-z0-9]+\.(pem|crt|cer|key)$/.test(lower) && /\.(php\d?|phtml|sh|exe|js|py|pl|cgi|jar)\./.test(lower)) {
		return 'The file name has a second, executable extension.';
	}
	if (size === 0) return 'The file is empty.';
	if (size > MAX_BYTES[kind]) return `The file is larger than ${MAX_BYTES[kind] >> 10} KiB.`;
	// eslint-disable-next-line no-control-regex
	if (/[\u0000-\u0008\u000b\u000c\u000e-\u001f]/.test(text)) return 'The file is not plain text PEM.';
	if (text.trimStart().startsWith('#!') || /<\?php|<script/i.test(text)) return 'The file contains executable code.';
	const labels = [...text.matchAll(BEGIN)].map((m) => m[1]);
	if (labels.length === 0) return 'No PEM block found. Expected a line starting with -----BEGIN.';
	if (kind === 'cert') {
		if (labels.some((l) => l !== 'CERTIFICATE')) return 'A certificate file may hold only CERTIFICATE blocks. Attach the private key below.';
	} else {
		if (labels.length !== 1 || !/PRIVATE KEY$/.test(labels[0])) return 'A key file must hold exactly one private key.';
		if (labels[0] === 'ENCRYPTED PRIVATE KEY' || /Proc-Type:\s*4,ENCRYPTED/.test(text)) return 'The key is encrypted. Remove the passphrase first.';
	}
	return '';
}

/** Read a picked file as text; the caller shows any error. */
export async function readCertFile(kind: CertFileKind, file: File): Promise<{ text: string; error: string }> {
	if (file.size > MAX_BYTES[kind] + 1024) return { text: '', error: checkCertFile(kind, file.name, file.size, '') };
	const text = await file.text();
	const error = checkCertFile(kind, file.name, file.size, text);
	return { text: error ? '' : text, error };
}
