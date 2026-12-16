<script lang="ts">
  import AccountSlide from './slides/AccountSlide.svelte'
  import { api, type Me, type OnboardingStatus } from '../lib/api'
  import { readReturnTarget } from './returnTarget'
  import { m } from '../lib/paraglide/messages.js'
  import { getLocale, locales, setLocale } from '../lib/paraglide/runtime.js'

  // The owner's local account, as a page of its own (not a dialog over the app),
  // on the same cloud background as the Yundera sign-in. It is the one setup
  // step left here: backups start on a password the host makes, and Maison's
  // notifications (and its own password dialog) take care of the rest.
  //
  // It opens only on demand (App.svelte, ?onboarding or ?onboarding=account):
  // Maison's local-account notification links here. "Later" leaves without
  // recording anything; once the account exists, the button marks the
  // onboarding completed and goes back to ?return=<URL> when a link sent one
  // (returnTarget.ts), else to Maison.
  let { me, status, ondone }: { me: Me; status: OnboardingStatus; ondone: (s: OnboardingStatus) => void } = $props()

  const localeNames: Record<string, string> = { en: 'English', fr: 'Français', ko: '한국어' }
  const returnTo = readReturnTarget()

  // svelte-ignore state_referenced_locally
  let current = $state<OnboardingStatus>({ ...status })
  let busy = $state(false)

  function onclaimed(s: { claimed: boolean; completed: boolean; username: string }) {
    current.claimed = s.claimed
    current.completed = s.completed
    current.username = s.username
  }

  // "Later": leave without marking anything. Maison's notification stays until
  // the account exists.
  function later() {
    busy = true
    location.assign(returnTo ?? me.links.maison)
  }

  async function finish(to?: string) {
    busy = true
    try {
      await api.post('/api/onboarding/complete')
    } catch {
      // Not worth blocking on.
    }
    if (to) location.assign(to)
    else if (returnTo) location.replace(returnTo)
    else ondone({ ...current, completed: true })
  }
</script>

<div class="screen">
  <header>
    <div class="brand"><img src="/icon.svg" alt="" width="34" height="34" /><span>Yundera</span></div>
    <select aria-label={m.language()} value={getLocale()} onchange={(e) => setLocale((e.currentTarget as HTMLSelectElement).value as (typeof locales)[number])}>
      {#each locales as l (l)}
        <option value={l}>{localeNames[l] ?? l}</option>
      {/each}
    </select>
  </header>

  <main>
    <section class="panel">
      <AccountSlide status={current} {onclaimed} />

      {#if current.claimed}
        <div class="actions">
          {#if returnTo}
            <button class="primary wide" disabled={busy} onclick={() => finish()}>{m.onboarding_back()}</button>
          {:else}
            <button class="primary wide" disabled={busy} onclick={() => finish(me.links.maison)}>{m.open_my_apps()}</button>
            <button class="link" disabled={busy} onclick={() => finish()}>{m.onboarding_to_settings()}</button>
          {/if}
        </div>
      {:else}
        <nav class="nav">
          <span></span>
          <button type="button" class="link" disabled={busy} onclick={later}>{m.onboarding_later()}</button>
        </nav>
        <p class="skiphint">{m.onboarding_later_hint()}</p>
      {/if}
    </section>
  </main>
</div>

<style>
  .screen {
    position: fixed;
    inset: 0;
    overflow-y: auto;
    display: flex;
    flex-direction: column;
    background:
      linear-gradient(180deg, rgb(7 33 53 / 0.15), rgb(7 33 53 / 0.35)),
      url('/onboarding-bg.jpg') center / cover no-repeat;
    z-index: 50;
  }
  header {
    display: flex;
    justify-content: space-between;
    align-items: center;
    padding: 16px clamp(16px, 4vw, 40px);
  }
  .brand {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    font-family: var(--font-brand);
    font-weight: 700;
    font-size: 1.35rem;
    color: #fff;
    text-shadow: 0 1px 6px rgb(7 33 53 / 0.45);
  }
  header select {
    background: rgb(255 255 255 / 0.85);
    color: #294056;
    border-color: transparent;
    font-size: 0.85rem;
  }
  main {
    flex: 1;
    display: grid;
    place-items: center;
    padding: 1rem 16px 3rem;
  }
  .panel {
    width: min(480px, 100%);
    background: var(--surface);
    border-radius: 20px;
    padding: clamp(1.25rem, 4vw, 2.25rem);
    box-shadow: 0 20px 60px rgb(7 33 53 / 0.3);
    position: relative;
    overflow: hidden;
  }
  .panel::before {
    content: '';
    position: absolute;
    inset: 0 0 auto 0;
    height: 5px;
    background: var(--brand-gradient);
  }
  .panel :global(h1) {
    font-size: 1.6rem;
    margin: 0.25rem 0 0.5rem;
  }
  .panel :global(.lead) {
    color: var(--text-muted);
    margin: 0 0 1.25rem;
  }
  .nav {
    display: flex;
    justify-content: space-between;
    align-items: center;
    margin-top: 1.5rem;
    padding-top: 1rem;
    border-top: 1px solid var(--border);
  }
  .skiphint {
    margin: 0.5rem 0 0;
    font-size: 0.8rem;
    color: var(--text-subtle);
    text-align: right;
  }
  .panel :global(.wide) {
    width: 100%;
    justify-content: center;
    padding: 0.7rem 1rem;
    font-size: 1rem;
  }
  .actions {
    margin-top: 1.5rem;
    display: grid;
    gap: 0.75rem;
    justify-items: center;
  }
</style>
