import { apiFetch, PasskeyCredential } from "../api";

const E2EE_PREF_KEY = "pantheon_artifact_e2ee";
const HKDF_SALT = new TextEncoder().encode("pantheon-e2ee-hkdf-salt-v1");
const HKDF_INFO = new TextEncoder().encode("pantheon-artifact-aes-256-gcm-v1");
const AES_GCM_IV_BYTES = 12;

// In-memory only WebCrypto AES-256-GCM key derived from WebAuthn PRF output.
// Never persisted to localStorage, sessionStorage, or IndexedDB.
let activeE2EEKey: CryptoKey | null = null;

interface PasskeyDescriptorJSON {
  type: PublicKeyCredentialType;
  id: string;
  transports?: AuthenticatorTransport[];
}

interface PasskeyPRFEvalJSON {
  first?: string;
  second?: string;
}

interface PasskeyExtensionsJSON {
  prf?: {
    eval?: PasskeyPRFEvalJSON;
  };
}

interface PublicKeyCredentialCreationOptionsPayload {
  rp: PublicKeyCredentialRpEntity;
  user: {
    id: string;
    name: string;
    displayName: string;
  };
  challenge: string;
  pubKeyCredParams: PublicKeyCredentialParameters[];
  timeout?: number;
  excludeCredentials?: PasskeyDescriptorJSON[];
  authenticatorSelection?: AuthenticatorSelectionCriteria;
  attestation?: AttestationConveyancePreference;
  extensions?: PasskeyExtensionsJSON;
}

interface PublicKeyCredentialRequestOptionsPayload {
  challenge: string;
  timeout?: number;
  rpId?: string;
  allowCredentials?: PasskeyDescriptorJSON[];
  userVerification?: UserVerificationRequirement;
  extensions?: PasskeyExtensionsJSON;
}

interface RegisterBeginResponse {
  challenge_id: string;
  publicKey: PublicKeyCredentialCreationOptionsPayload;
}

interface RegisterFinishResponse {
  credential: PasskeyCredential;
}

interface LoginBeginResponse {
  challenge_id: string;
  publicKey: PublicKeyCredentialRequestOptionsPayload;
}

export interface PasskeyLoginResult {
  authenticated: boolean;
  identity?: unknown;
  prf_derived: boolean;
}

export interface PasskeyRegisterResult {
  credential: PasskeyCredential;
  prf_supported: boolean;
}

function toArrayBufferBytes(input: Uint8Array | ArrayBuffer | ArrayBufferView): Uint8Array<ArrayBuffer> {
  if (input instanceof ArrayBuffer) {
    const out = new Uint8Array(new ArrayBuffer(input.byteLength));
    out.set(new Uint8Array(input));
    return out;
  }
  const view = input instanceof Uint8Array
    ? input
    : new Uint8Array(input.buffer, input.byteOffset, input.byteLength);
  const out = new Uint8Array(new ArrayBuffer(view.byteLength));
  out.set(view);
  return out;
}

export function b64uToBytes(input: string): Uint8Array<ArrayBuffer> {
  const normalized = input.replace(/-/g, "+").replace(/_/g, "/");
  const padLen = (4 - (normalized.length % 4)) % 4;
  const padded = normalized + "=".repeat(padLen);
  const binary = window.atob(padded);
  const out = new Uint8Array(new ArrayBuffer(binary.length));
  for (let i = 0; i < binary.length; i++) {
    out[i] = binary.charCodeAt(i);
  }
  return out;
}

export function bytesToB64u(bytes: Uint8Array | ArrayBuffer): string {
  const view = bytes instanceof ArrayBuffer ? new Uint8Array(bytes) : bytes;
  let binary = "";
  for (let i = 0; i < view.byteLength; i++) {
    binary += String.fromCharCode(view[i]);
  }
  return window.btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/g, "");
}

export function isPasskeySupported(): boolean {
  return (
    typeof window !== "undefined" &&
    typeof window.PublicKeyCredential !== "undefined" &&
    typeof navigator !== "undefined" &&
    Boolean(navigator.credentials)
  );
}

export function hasActiveE2EEKey(): boolean {
  return activeE2EEKey !== null;
}

export function clearActiveE2EEKey(): void {
  activeE2EEKey = null;
}

export function getArtifactE2EEPreference(): boolean {
  try {
    return localStorage.getItem(E2EE_PREF_KEY) === "true";
  } catch {
    return false;
  }
}

export function setArtifactE2EEPreference(enabled: boolean): void {
  try {
    if (enabled) localStorage.setItem(E2EE_PREF_KEY, "true");
    else localStorage.removeItem(E2EE_PREF_KEY);
  } catch {
    // Ignore storage errors in restricted contexts.
  }
  if (!enabled) {
    clearActiveE2EEKey();
  }
}

async function deriveInMemoryE2EEKey(prfOutput: ArrayBuffer | ArrayBufferView): Promise<boolean> {
  if (typeof crypto === "undefined" || !crypto.subtle) return false;
  const rawBytes = toArrayBufferBytes(prfOutput);
  if (rawBytes.byteLength === 0) return false;

  const ikm = await crypto.subtle.importKey("raw", rawBytes, "HKDF", false, ["deriveKey"]);
  const saltBytes = toArrayBufferBytes(HKDF_SALT);
  const infoBytes = toArrayBufferBytes(HKDF_INFO);
  activeE2EEKey = await crypto.subtle.deriveKey(
    {
      name: "HKDF",
      hash: "SHA-256",
      salt: saltBytes,
      info: infoBytes,
    },
    ikm,
    { name: "AES-GCM", length: 256 },
    false,
    ["encrypt", "decrypt"]
  );
  return true;
}

function normalizeWebAuthnError(err: unknown, fallback: string): Error {
  if (err instanceof DOMException) {
    if (err.name === "NotAllowedError" || err.name === "AbortError") {
      return new Error("Passkey request was cancelled");
    }
    if (err.name === "InvalidStateError") {
      return new Error("This passkey is already registered on this device");
    }
    if (err.name === "SecurityError") {
      return new Error("Passkeys require a secure HTTPS or localhost origin");
    }
    return new Error(err.message || fallback);
  }
  if (err instanceof Error) return err;
  return new Error(fallback);
}

export async function registerPasskey(name: string): Promise<PasskeyRegisterResult> {
  if (!isPasskeySupported()) {
    throw new Error("Passkeys are not supported in this browser");
  }

  const label = name.trim() || "This device";
  const begin = await apiFetch<RegisterBeginResponse>("/api/v1/auth/passkey/register/begin", {
    method: "POST",
    json: { name: label },
  });

  const pk = begin.publicKey;
  const creationOptions: PublicKeyCredentialCreationOptions = {
    rp: pk.rp,
    user: {
      id: b64uToBytes(pk.user.id),
      name: pk.user.name,
      displayName: pk.user.displayName,
    },
    challenge: b64uToBytes(pk.challenge),
    pubKeyCredParams: pk.pubKeyCredParams,
    timeout: pk.timeout,
    excludeCredentials: pk.excludeCredentials?.map((c) => ({
      type: c.type,
      id: b64uToBytes(c.id),
      transports: c.transports,
    })),
    authenticatorSelection: pk.authenticatorSelection,
    attestation: pk.attestation,
    extensions: { prf: {} } as AuthenticationExtensionsClientInputs,
  };

  let created: Credential | null;
  try {
    created = await navigator.credentials.create({ publicKey: creationOptions });
  } catch (err) {
    throw normalizeWebAuthnError(err, "Passkey registration failed");
  }

  if (!created || created.type !== "public-key") {
    throw new Error("Browser returned an invalid passkey credential");
  }

  const cred = created as PublicKeyCredential;
  const response = cred.response as AuthenticatorAttestationResponse;
  const extResults = cred.getClientExtensionResults();
  const prfSupported = Boolean(extResults?.prf?.enabled);

  const finished = await apiFetch<RegisterFinishResponse>("/api/v1/auth/passkey/register/finish", {
    method: "POST",
    json: {
      challenge_id: begin.challenge_id,
      name: label,
      id: cred.id,
      rawId: bytesToB64u(cred.rawId),
      response: {
        clientDataJSON: bytesToB64u(response.clientDataJSON),
        attestationObject: bytesToB64u(response.attestationObject),
      },
      prf_supported: prfSupported,
    },
  });

  return {
    credential: finished.credential,
    prf_supported: prfSupported,
  };
}

export async function loginWithPasskey(): Promise<PasskeyLoginResult> {
  if (!isPasskeySupported()) {
    throw new Error("Passkeys are not supported in this browser");
  }

  const begin = await apiFetch<LoginBeginResponse>("/api/v1/auth/passkey/login/begin", {
    method: "POST",
    json: {},
  });

  const pk = begin.publicKey;
  const prfEval = pk.extensions?.prf?.eval;
  let extensions: AuthenticationExtensionsClientInputs | undefined;
  if (prfEval?.first) {
    const evalInput: { first: Uint8Array<ArrayBuffer>; second?: Uint8Array<ArrayBuffer> } = {
      first: b64uToBytes(prfEval.first),
    };
    if (prfEval.second) {
      evalInput.second = b64uToBytes(prfEval.second);
    }
    extensions = { prf: { eval: evalInput } } as AuthenticationExtensionsClientInputs;
  }

  const requestOptions: PublicKeyCredentialRequestOptions = {
    challenge: b64uToBytes(pk.challenge),
    timeout: pk.timeout,
    rpId: pk.rpId,
    allowCredentials: pk.allowCredentials?.map((c) => ({
      type: c.type,
      id: b64uToBytes(c.id),
      transports: c.transports,
    })),
    userVerification: pk.userVerification,
    ...(extensions ? { extensions } : {}),
  };

  let assertionCred: Credential | null;
  try {
    assertionCred = await navigator.credentials.get({ publicKey: requestOptions });
  } catch (err) {
    throw normalizeWebAuthnError(err, "Passkey sign in failed");
  }

  if (!assertionCred || assertionCred.type !== "public-key") {
    throw new Error("Browser returned an invalid passkey assertion");
  }

  const cred = assertionCred as PublicKeyCredential;
  const response = cred.response as AuthenticatorAssertionResponse;
  const extResults = cred.getClientExtensionResults();

  let prfDerived = false;
  const prfFirst = extResults?.prf?.results?.first;
  if (prfFirst) {
    try {
      prfDerived = await deriveInMemoryE2EEKey(prfFirst);
    } catch {
      prfDerived = false;
    }
  }

  const finishBody: {
    challenge_id: string;
    id: string;
    rawId: string;
    response: {
      clientDataJSON: string;
      authenticatorData: string;
      signature: string;
      userHandle?: string;
    };
  } = {
    challenge_id: begin.challenge_id,
    id: cred.id,
    rawId: bytesToB64u(cred.rawId),
    response: {
      clientDataJSON: bytesToB64u(response.clientDataJSON),
      authenticatorData: bytesToB64u(response.authenticatorData),
      signature: bytesToB64u(response.signature),
      ...(response.userHandle && response.userHandle.byteLength > 0
        ? { userHandle: bytesToB64u(response.userHandle) }
        : {}),
    },
  };

  const finished = await apiFetch<{ authenticated: boolean; identity?: unknown }>("/api/v1/auth/passkey/login/finish", {
    method: "POST",
    json: finishBody,
  });

  if (!finished.authenticated) {
    clearActiveE2EEKey();
  }

  return {
    authenticated: Boolean(finished.authenticated),
    identity: finished.identity,
    prf_derived: prfDerived,
  };
}

export async function encryptBytes(data: Uint8Array): Promise<Uint8Array> {
  if (!activeE2EEKey) {
    throw new Error("E2EE key is not active in memory");
  }
  if (typeof crypto === "undefined" || !crypto.subtle) {
    throw new Error("WebCrypto is unavailable in this environment");
  }

  const iv = crypto.getRandomValues(new Uint8Array(new ArrayBuffer(AES_GCM_IV_BYTES)));
  const plaintext = toArrayBufferBytes(data);
  const cipherBuf = await crypto.subtle.encrypt({ name: "AES-GCM", iv }, activeE2EEKey, plaintext);
  const cipherBytes = new Uint8Array(cipherBuf);
  const out = new Uint8Array(AES_GCM_IV_BYTES + cipherBytes.byteLength);
  out.set(iv, 0);
  out.set(cipherBytes, AES_GCM_IV_BYTES);
  return out;
}

export async function decryptBytes(payload: Uint8Array): Promise<Uint8Array> {
  if (!activeE2EEKey) {
    throw new Error("E2EE key is not active in memory");
  }
  if (typeof crypto === "undefined" || !crypto.subtle) {
    throw new Error("WebCrypto is unavailable in this environment");
  }
  if (payload.byteLength <= AES_GCM_IV_BYTES) {
    throw new Error("Encrypted payload is truncated");
  }

  const iv = toArrayBufferBytes(payload.subarray(0, AES_GCM_IV_BYTES));
  const ciphertext = toArrayBufferBytes(payload.subarray(AES_GCM_IV_BYTES));
  const plainBuf = await crypto.subtle.decrypt({ name: "AES-GCM", iv }, activeE2EEKey, ciphertext);
  return new Uint8Array(plainBuf);
}
