import { baseFromLocation, request } from './api';

export async function keyRequest(operation: string, body: Record<string, unknown> = {}) {
  const result = await request<any>(`${baseFromLocation()}/security/keys`, { method: 'POST', body: JSON.stringify({ operation, ...body }) });
  if (!result?.status) throw new Error(result?.msg || 'Security key request failed');
  return result;
}
function decode(value: string): ArrayBuffer {
  const binary = atob(value.replace(/-/g, '+').replace(/_/g, '/'));
  return Uint8Array.from(binary, char => char.charCodeAt(0)).buffer;
}
function encode(value: ArrayBuffer): string {
  return btoa(String.fromCharCode(...new Uint8Array(value))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}
export function keyAvailable() {
  return window.isSecureContext && typeof PublicKeyCredential !== 'undefined' && !!navigator.credentials;
}
export async function useKey(register: boolean, name = '') {
  if (!keyAvailable()) throw new Error('安全密钥需要 HTTPS 或 localhost 及支持 WebAuthn 的浏览器');
  const kind = register ? 'register' : 'login';
  const { options } = await keyRequest(`${kind}_begin`);
  const publicKey = options.publicKey;
  publicKey.challenge = decode(publicKey.challenge);
  if (publicKey.user) publicKey.user.id = decode(publicKey.user.id);
  for (const field of ['excludeCredentials', 'allowCredentials']) {
    if (publicKey[field]) publicKey[field] = publicKey[field].map((item: any) => ({ ...item, id: decode(item.id) }));
  }
  const key = (register ? await navigator.credentials.create({ publicKey }) : await navigator.credentials.get({ publicKey })) as PublicKeyCredential | null;
  if (!key) throw new Error('安全密钥操作已取消');
  const response = key.response;
  const credential = {
    id: key.id, rawId: encode(key.rawId), type: key.type,
    authenticatorAttachment: key.authenticatorAttachment,
    clientExtensionResults: key.getClientExtensionResults(),
    response: response instanceof AuthenticatorAttestationResponse ? {
      clientDataJSON: encode(response.clientDataJSON), attestationObject: encode(response.attestationObject), transports: response.getTransports(),
    } : {
      clientDataJSON: encode(response.clientDataJSON),
      authenticatorData: encode((response as AuthenticatorAssertionResponse).authenticatorData),
      signature: encode((response as AuthenticatorAssertionResponse).signature),
      userHandle: (response as AuthenticatorAssertionResponse).userHandle ? encode((response as AuthenticatorAssertionResponse).userHandle!) : null,
    },
  };
  await keyRequest(`${kind}_finish`, { credential, name });
}
export function keyError(error: unknown) {
  if (error instanceof DOMException && ['NotAllowedError', 'AbortError', 'InvalidStateError'].includes(error.name)) return '安全密钥操作已取消或密钥不可用';
  return (error as Error).message;
}
