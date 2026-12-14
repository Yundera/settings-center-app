<script lang="ts">
  import Card from '../lib/Card.svelte'
  import Dialog from '../lib/Dialog.svelte'
  import Explain from '../lib/Explain.svelte'
  import Pill from '../lib/Pill.svelte'
  import { api, type Me, type MigrationView, type PreflightCheck } from '../lib/api'
  import { dateTime } from '../lib/format'
  import { errorText } from '../lib/t'
  import { m } from '../lib/paraglide/messages.js'

  // App.svelte hands every page `me`; this one does not need it.
  let _props: { me: Me } = $props()

  let view = $state<MigrationView | null>(null)
  let loadError = $state('')
  let busy = $state(false)
  let actionError = $state('')
  let checks = $state<PreflightCheck[] | null>(null)
  let checksOk = $state(false)
  let confirmStart = $state(false)
  let confirmCancel = $state(false)

  async function load() {
    try {
      view = await api.get<MigrationView>('/api/migration')
      loadError = ''
    } catch (e) {
      loadError = errorText(e)
    }
  }
  load()

  // While a move runs, follow it.
  $effect(() => {
    if (!view?.running) return
    const t = setInterval(load, 5000)
    return () => clearInterval(t)
  })

  const reasons: Record<string, () => string> = {
    'plan-change': () => m.migration_reason_plan_change(),
    'host-retirement': () => m.migration_reason_host_retirement(),
    'os-phase-out': () => m.migration_reason_os_phase_out(),
    'owner-request': () => m.migration_reason_owner_request(),
  }
  const at = (s: number) => dateTime(s * 1000)
  const targetIp = (t: string) => t.split('@')[1] ?? t

  async function preflight() {
    busy = true
    actionError = ''
    try {
      const r = await api.post<{ preflight: { ok: boolean; checks: PreflightCheck[] } }>('/api/migration/preflight', {})
      checks = r.preflight.checks
      checksOk = r.preflight.ok
    } catch (e) {
      actionError = errorText(e)
    } finally {
      busy = false
    }
  }

  async function act(path: string) {
    confirmStart = confirmCancel = false
    busy = true
    actionError = ''
    try {
      await api.post(path, {})
      await load()
    } catch (e) {
      actionError = errorText(e)
    } finally {
      busy = false
    }
  }

  async function revoke(rid: string) {
    busy = true
    actionError = ''
    try {
      await api.post('/api/migration/grant/revoke', { rid })
      await load()
    } catch (e) {
      actionError = errorText(e)
    } finally {
      busy = false
    }
  }

  const tone = (s: string) => (s === 'ok' || s === 'done' ? 'ok' : s === 'warn' ? 'warn' : s === 'fail' || s === 'failed' ? 'bad' : undefined)
</script>

<div class="page-intro">
  <h1>{m.migration_title()}</h1>
  <p>{m.migration_intro()} <Explain>{m.explain_migration()}</Explain></p>
</div>

{#if loadError}<Card tone="bad"><p class="error">{loadError}</p></Card>{/if}

{#if view}
  {#if !view.order}
    <Card><p>{m.migration_none()}</p></Card>
  {:else}
    {@const o = view.order}
    <div class="stack">
      <Card tone={view.state === 'awaiting-approval' ? 'warn' : view.state === 'cancelled' ? undefined : 'info'}>
        <div class="row">
          <h2>{reasons[o.reason]?.() ?? o.reason}</h2>
          {#if view.state === 'started'}<Pill tone="info">{m.migration_state_started()}</Pill>
          {:else if view.state === 'scheduled'}<Pill tone="info">{m.migration_state_scheduled()}</Pill>
          {:else if view.state === 'awaiting-approval'}<Pill tone="warn">{m.migration_state_awaiting()}</Pill>
          {:else if view.state === 'cancelled'}<Pill>{m.migration_state_cancelled()}</Pill>{/if}
        </div>
        {#if view.state === 'scheduled'}
          <p>{o.notBefore > Date.now() / 1000 ? m.migration_scheduled_at({ when: at(o.notBefore) }) : m.migration_scheduled_tonight()}</p>
          {#if o.granted}<p class="muted">{m.migration_granted_note()}</p>{/if}
        {:else if view.state === 'awaiting-approval'}
          <p>{m.migration_awaiting()}</p>
        {/if}
        {#if o.deadline}<p class="note">{m.migration_deadline({ when: at(o.deadline) })}</p>{/if}
        <dl>
          <dt>{m.migration_target()} <Explain>{m.explain_migration_target()}</Explain></dt>
          <dd class="mono">{targetIp(o.target)}</dd>
          <dt>{m.migration_fingerprint()} <Explain>{m.explain_migration_fingerprint()}</Explain></dt>
          <dd class="mono">{view.fingerprint || '—'}</dd>
          <dt>{m.migration_received()}</dt>
          <dd>{at(o.receivedAt)}</dd>
        </dl>
        {#if o.state === 'pending'}
          <div class="row">
            <button onclick={preflight} disabled={busy}>{busy ? m.working() : m.migration_check()}</button>
            <button class="primary" onclick={() => (confirmStart = true)} disabled={busy || view.running}>{m.migration_start()}</button>
          </div>
        {:else if view.running}
          <div class="row"><button class="danger" onclick={() => (confirmCancel = true)} disabled={busy}>{m.migration_cancel()}</button></div>
        {/if}
        {#if actionError}<p class="error">{actionError}</p>{/if}
      </Card>

      {#if checks}
        <Card title={m.migration_checks_title()} tone={checksOk ? 'ok' : 'bad'}>
          <p class="muted">{checksOk ? m.migration_checks_ok() : m.migration_checks_bad()}</p>
          <ul class="checks">
            {#each checks as c (c.name)}
              <li><Pill tone={tone(c.status)}>{c.status}</Pill> <span class="mono">{c.name}</span> {c.message}</li>
            {/each}
          </ul>
        </Card>
      {/if}

      {#if view.run}
        {@const r = view.run}
        <Card title={m.migration_progress_title()} tone={r.error ? 'bad' : undefined}>
          {#if r.error}<p class="error">{r.error}</p>{/if}
          <ol class="steps">
            {#each r.steps as s (s.key)}
              <li><Pill tone={tone(s.status)}>{s.status}</Pill> {s.label}{#if s.message}<span class="muted"> — {s.message}</span>{/if}</li>
            {/each}
          </ol>
          {#if view.running && r.copy?.percent}<p class="muted">{m.migration_copy({ percent: String(r.copy.percent), eta: r.copy.eta ?? '—' })}</p>{/if}
        </Card>
      {/if}
    </div>
  {/if}

  {#if view.grants?.length}
    <div class="grants">
      <Card title={m.migration_grants_title()}>
        <p class="muted">{m.migration_grants_intro()}</p>
        <ul>
          {#each view.grants as g (g.rid)}
            {@const live = !g.revokedAt && g.exp > Date.now() / 1000}
            <li>
              <div>
                <strong>{reasons[g.reason]?.() ?? g.reason}</strong>{#if g.planName} · {g.planName}{/if}
                <div class="muted">{m.migration_grant_line({ on: at(g.grantedAt), end: at(g.exp) })}</div>
              </div>
              {#if live}
                <button class="danger" onclick={() => revoke(g.rid)} disabled={busy}>{m.migration_grant_revoke()}</button>
              {:else}
                <Pill>{g.revokedAt ? m.migration_grant_revoked() : m.migration_grant_expired()}</Pill>
              {/if}
            </li>
          {/each}
        </ul>
        {#if actionError && !view.order}<p class="error">{actionError}</p>{/if}
      </Card>
    </div>
  {/if}
{/if}

<Dialog open={confirmStart} title={m.migration_start_confirm()} onclose={() => (confirmStart = false)}>
  <p>{m.migration_start_warning()}</p>
  {#snippet actions()}
    <button onclick={() => (confirmStart = false)}>{m.cancel()}</button>
    <button class="primary" onclick={() => act('/api/migration/start')}>{m.migration_start()}</button>
  {/snippet}
</Dialog>

<Dialog open={confirmCancel} title={m.migration_cancel_confirm()} onclose={() => (confirmCancel = false)}>
  <p>{m.migration_cancel_warning()}</p>
  {#snippet actions()}
    <button onclick={() => (confirmCancel = false)}>{m.cancel()}</button>
    <button class="danger" onclick={() => act('/api/migration/cancel')}>{m.migration_cancel()}</button>
  {/snippet}
</Dialog>

<style>
  h2 {
    font-size: 1.05rem;
    margin: 0;
  }
  dl {
    display: grid;
    grid-template-columns: max-content 1fr;
    gap: 0.35rem 1rem;
    margin: 0.75rem 0;
  }
  dt {
    color: var(--text-muted);
  }
  dd {
    margin: 0;
    overflow-wrap: anywhere;
  }
  .note {
    background: var(--warn-bg);
    color: var(--warn-fg);
    padding: 0.55rem 0.75rem;
    border-radius: 10px;
  }
  .grants {
    margin-top: 1rem;
  }
  .grants ul {
    list-style: none;
    margin: 0.5rem 0 0;
    padding: 0;
    display: grid;
    gap: 0.6rem;
  }
  .grants li {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 1rem;
  }
  .checks,
  .steps {
    margin: 0.5rem 0 0;
    padding-left: 1.2rem;
    display: grid;
    gap: 0.35rem;
  }
</style>
