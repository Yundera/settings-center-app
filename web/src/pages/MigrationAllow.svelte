<script lang="ts">
  // The Allow page (/migration/allow?request=<jws>). The Yundera dashboard sends
  // the owner here when they ask for a change that moves this server: one OK,
  // then the move runs on its own (internal/migration/grant.go).
  import Card from '../lib/Card.svelte'
  import Explain from '../lib/Explain.svelte'
  import { api, type Me, type MigrationRequestView } from '../lib/api'
  import { dateTime } from '../lib/format'
  import { errorText } from '../lib/t'
  import { m } from '../lib/paraglide/messages.js'

  let _props: { me: Me } = $props()

  const request = new URLSearchParams(location.search).get('request') ?? ''
  let view = $state<MigrationRequestView | null>(null)
  let loadError = $state('')
  let busy = $state(false)
  let actionError = $state('')
  let done = $state(false)

  if (request) {
    api
      .post<MigrationRequestView>('/api/migration/request', { request })
      .then((v) => (view = v))
      .catch((e) => (loadError = errorText(e)))
  }

  const reasons: Record<string, () => string> = {
    'plan-change': () => m.migration_reason_plan_change(),
    'host-retirement': () => m.migration_reason_host_retirement(),
    'os-phase-out': () => m.migration_reason_os_phase_out(),
    'owner-request': () => m.migration_reason_owner_request(),
  }

  /** The signed dashboard URL, with what the owner chose. */
  function back(url: string, denied: boolean): string {
    const u = new URL(url)
    if (denied) u.searchParams.set('denied', '1')
    return u.toString()
  }

  async function allow() {
    busy = true
    actionError = ''
    try {
      const r = await api.post<{ returnUrl: string }>('/api/migration/grant', { request })
      done = true
      location.assign(back(r.returnUrl, false))
    } catch (e) {
      actionError = errorText(e)
      busy = false
    }
  }
</script>

<div class="page-intro">
  <h1>{m.migration_allow_title()}</h1>
  <p>{m.migration_allow_intro()} <Explain>{m.explain_migration_allow()}</Explain></p>
</div>

{#if !request}
  <Card tone="bad"><p>{m.migration_allow_missing()}</p></Card>
{:else if loadError}
  <Card tone="bad"><p class="error">{loadError}</p></Card>
{:else if view}
  <Card tone={view.granted || done ? 'ok' : 'info'}>
    <dl>
      <dt>{m.migration_allow_reason()}</dt>
      <dd>{reasons[view.reason]?.() ?? view.reason}</dd>
      {#if view.planName}
        <dt>{m.migration_allow_plan()}</dt>
        <dd>{view.planName}</dd>
      {/if}
      <dt>{m.migration_allow_valid()}</dt>
      <dd>{dateTime(view.exp * 1000)}</dd>
    </dl>
    <p>{m.migration_allow_what()}</p>
    {#if done}
      <p>{m.migration_allow_done()}</p>
    {:else if view.granted}
      <p>{m.migration_allow_already()}</p>
      <div class="row"><a class="button primary" href={back(view.returnUrl, false)}>{m.migration_allow_back()}</a></div>
    {:else}
      <div class="row">
        <a class="button" href={back(view.returnUrl, true)}>{m.migration_allow_not_now()}</a>
        <button class="primary" onclick={allow} disabled={busy}>{busy ? m.working() : m.migration_allow_button()}</button>
      </div>
    {/if}
    {#if actionError}<p class="error">{actionError}</p>{/if}
  </Card>
{:else}
  <p class="muted">{m.loading()}</p>
{/if}

<style>
  dl {
    display: grid;
    grid-template-columns: max-content 1fr;
    gap: 0.35rem 1rem;
    margin: 0 0 0.75rem;
  }
  dt {
    color: var(--text-muted);
  }
  dd {
    margin: 0;
  }
</style>
