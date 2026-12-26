import { useEffect, useState } from 'preact/hooks';
import { api, NotFoundError } from '../api/client.js';
import type { components } from '../api/types.js';
import { confirmDialog } from '../util/dialog.js';
import { Requester } from './Requester.js';
import { DeviceApproval } from './DeviceApproval.js';

type ApiToken = components['schemas']['APIToken'];

export function ApiTokens() {
    const [pending, setPending] = useState<components['schemas']['DeviceRequest'][]>([]);
    const [tokens, setTokens] = useState<ApiToken[]>([]);
    const [tokenError, setTokenError] = useState('');
    const [loading, setLoading] = useState(true);
    const [busy, setBusy] = useState(false);

    async function reload() {
        setTokenError(''); setLoading(true);
        try { const [tokens, pending] = await Promise.all([api.tokens.list(), api.device.pending()]); setTokens(tokens.items); setPending(pending); }
        catch (e) { setTokenError(e instanceof Error ? e.message : 'Could not load API tokens'); }
        finally { setLoading(false); }
    }
    useEffect(() => {
        void reload();
    }, []);

    async function clearPending() {
        if (busy) return;
        setBusy(true);
        try {
            if (!await confirmDialog({ title: 'Clear pending requests', body: 'Cancel pending logins and remove retained denials? Approved exchanges and existing API tokens are preserved. Issuance quotas are not reset.', confirmLabel: 'Clear pending requests', cancelLabel: 'Keep', danger: true })) return;
            await api.device.clearPending();
            await reload();
        } catch (e) { setTokenError(e instanceof Error ? e.message : 'Could not clear pending requests'); }
        finally { setBusy(false); }
    }

    async function revoke(token: ApiToken) {
        if (busy) return;
        setBusy(true);
        try {
            if (!await confirmDialog({ title: 'Revoke API token', body: `Revoke "${token.name}"? Any client using it will immediately lose access.`, confirmLabel: 'Revoke', cancelLabel: 'Keep', danger: true })) return;
            setTokenError('');
            await api.tokens.revoke(token.slug);
            setTokens(current => current.filter(item => item.slug !== token.slug));
            await reload();
        } catch (e) {
            if (e instanceof NotFoundError) {
                setTokens(current => current.filter(item => item.slug !== token.slug));
                await reload();
            } else setTokenError(e instanceof Error ? e.message : 'Could not revoke token');
        }
        finally { setBusy(false); }
    }

    return <section class="api-tokens-settings">
        <h3>API Tokens</h3>
        <p>Tokens have read-only access to the whole MyNotes API until they expire. Use mynotes-token login or create to obtain a token; existing token secrets cannot be shown again.</p>
        <DeviceApproval onDecision={() => void reload()} />
        <h3>Pending requests</h3>
        <p>Clearing cancels pending logins and removes retained denials, preserving approved exchanges and existing tokens.</p>
        <button type="button" disabled={busy} onClick={() => void clearPending()}>Clear pending requests</button>
        <ul>{pending.map((request, index) => <li key={index}><dl>
            <dt>Client</dt><dd>{request.client_id}</dd>
            <dt>Token name</dt><dd>{request.name}</dd>
            <dt>Requested access</dt><dd>Read-only access to the whole MyNotes API</dd>
            <dt>Requested lifetime</dt><dd>{request.lifetime}</dd>
            <dt>Requested</dt><dd>{Math.max(0, Math.floor((Date.now() - new Date(request.created_at).getTime()) / 60000))} minutes ago</dd>
            <Requester value={request.requester} />
        </dl></li>)}</ul>
        <h3>Existing tokens</h3>
        {tokenError && <p role="alert">{tokenError}</p>}
        {loading ? <p role="status">Loading API tokens…</p> : !tokenError && tokens.length === 0 && <p>No API tokens.</p>}
        <ul class="api-token-list">{tokens.map(token => <li key={token.slug}>
            <strong>{token.name}</strong> (<code>{token.slug}</code>) {new Date(token.expires_at).getTime() <= Date.now() ? '(expired)' : ''}
            <p>Expires {new Date(token.expires_at).toLocaleString()}</p>
            <button type="button" class="small-btn danger" disabled={busy} onClick={() => void revoke(token)}>Revoke</button>
        </li>)}</ul>
    </section>;
}
