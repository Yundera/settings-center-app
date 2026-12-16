<script lang="ts">
  import type { Snippet } from 'svelte'
  import { m } from './paraglide/messages.js'

  // A new password, the way a newcomer needs it: the rules shown up front and
  // ticked as they are met, a strength meter, and, like a password manager,
  // show / generate / copy icons in the field. A typed password gets a second
  // entry to catch typos; a generated one needs none. With requireSaved (the backup password, which nobody can recover for
  // them) the owner must also tick "I saved this password" first.
  //
  // `valid` is an output: the parent binds it to enable its submit button.
  let {
    value = $bindable(''),
    valid = $bindable(false),
    min,
    label,
    explain,
    confirm = true,
    requireSaved = false,
    disabled = false,
  }: {
    value?: string
    valid?: boolean
    min: number
    label: string
    explain?: Snippet
    confirm?: boolean
    requireSaved?: boolean
    disabled?: boolean
  } = $props()

  let again = $state('')
  let shown = $state(false)
  let saved = $state(false)
  let copied = $state(false)
  // The last generated value: while the field still holds it there is nothing to
  // retype, so the second entry is hidden (as in a password manager).
  let generated = $state('')
  const id = `pw-${Math.random().toString(36).slice(2, 9)}`

  const longEnough = $derived([...value].length >= min)
  const oneLine = $derived(!/[\r\n\0]/.test(value))
  const fromGenerator = $derived(value !== '' && value === generated)
  const askAgain = $derived(confirm && !fromGenerator)
  const matches = $derived(!askAgain || (again !== '' && again === value))

  // 0–4, rough on purpose: length counts most, mixing kinds of characters a bit.
  const strength = $derived.by(() => {
    if (!value) return 0
    const kinds = [/[a-z]/, /[A-Z]/, /[0-9]/, /[^a-zA-Z0-9]/].filter((re) => re.test(value)).length
    const len = [...value].length
    let s = len >= min ? 1 : 0
    if (len >= Math.max(min, 12)) s++
    if (len >= Math.max(min + 4, 16)) s++
    if (kinds >= 3 || len >= 24) s++
    return Math.min(s, 4)
  })
  const strengthLabel = $derived(
    [m.password_strength_0(), m.password_strength_1(), m.password_strength_2(), m.password_strength_3(), m.password_strength_4()][strength],
  )

  $effect(() => {
    valid = longEnough && oneLine && matches && (!requireSaved || saved)
  })

  // Bitwarden's default pattern: 14 characters of A–Z, a–z and 0–9 with at least
  // one of each (~83 bits), no symbols (awkward on AZERTY and phone keyboards) and
  // no separators. Unbiased: bytes past the last full multiple are rejected.
  const SETS = ['ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz', '0123456789']
  const ALPHABET = SETS.join('')
  const LENGTH = 14
  function randomBelow(n: number): number {
    const buf = new Uint8Array(1)
    const limit = 256 - (256 % n)
    for (;;) {
      crypto.getRandomValues(buf)
      if (buf[0] < limit) return buf[0] % n
    }
  }
  const pick = (chars: string) => chars[randomBelow(chars.length)]
  function generate() {
    const out = SETS.map(pick)
    while (out.length < LENGTH) out.push(pick(ALPHABET))
    // Shuffle so the guaranteed characters are not always first (Fisher–Yates).
    for (let i = out.length - 1; i > 0; i--) {
      const j = randomBelow(i + 1)
      ;[out[i], out[j]] = [out[j], out[i]]
    }
    value = out.join('')
    generated = value
    again = value
    shown = true
    saved = false
    copied = false
  }

  async function copy() {
    try {
      await navigator.clipboard.writeText(value)
      copied = true
    } catch {
      copied = false
    }
  }
</script>

<div class="pwfield">
  <label class="field" for={id}>
    <span>{label} {#if explain}{@render explain()}{/if}</span>
  </label>
  <div class="entry">
    <input
      {id}
      type={shown ? 'text' : 'password'}
      bind:value
      autocomplete="new-password"
      autocapitalize="off"
      spellcheck="false"
      {disabled}
      required
    />
    <div class="icons">
      <button type="button" class="icon" onclick={() => (shown = !shown)} aria-pressed={shown} title={shown ? m.password_hide() : m.password_show()} aria-label={shown ? m.password_hide() : m.password_show()} {disabled}>
        {#if shown}
          <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M3 3l18 18M10.6 10.6a2 2 0 0 0 2.8 2.8M9.9 5.1A10.6 10.6 0 0 1 12 5c5 0 9 4.5 10 7a12.6 12.6 0 0 1-3.2 4.3M6.6 6.6A12.4 12.4 0 0 0 2 12c1 2.5 5 7 10 7a10 10 0 0 0 5.4-1.6" /></svg>
        {:else}
          <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M2 12c1-2.5 5-7 10-7s9 4.5 10 7c-1 2.5-5 7-10 7S3 14.5 2 12z" /><circle cx="12" cy="12" r="3" /></svg>
        {/if}
      </button>
      <button type="button" class="icon" onclick={generate} title={m.password_generate()} aria-label={m.password_generate()} {disabled}>
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M20 11a8 8 0 0 0-14.6-4.5M4 4v4h4M4 13a8 8 0 0 0 14.6 4.5M20 20v-4h-4" /></svg>
      </button>
      {#if value}
        <button type="button" class="icon" onclick={copy} title={copied ? m.copied() : m.copy()} aria-label={copied ? m.copied() : m.copy()} {disabled}>
          {#if copied}
            <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M5 12l5 5L20 7" /></svg>
          {:else}
            <svg viewBox="0 0 24 24" aria-hidden="true"><rect x="9" y="9" width="11" height="11" rx="2" /><path d="M5 15V5a2 2 0 0 1 2-2h8" /></svg>
          {/if}
        </button>
      {/if}
    </div>
  </div>
  <p class="hint">{m.password_generator_hint()}</p>

  <div class="meter" aria-hidden="true"><span class="s{strength}" style:width={`${strength * 25}%`}></span></div>
  <p class="hint">{m.password_strength({ level: strengthLabel })}</p>

  <ul class="rules">
    <li class:met={longEnough}>{m.password_rule_length({ min })}</li>
    {#if askAgain}<li class:met={matches}>{m.password_rule_match()}</li>{/if}
  </ul>

  {#if askAgain}
    <label class="field">
      {m.password_again()}
      <input type={shown ? 'text' : 'password'} bind:value={again} autocomplete="new-password" autocapitalize="off" spellcheck="false" {disabled} required />
      {#if again !== '' && again !== value}<span class="hint error">{m.onboarding_mismatch()}</span>{/if}
    </label>
  {/if}

  {#if requireSaved}
    <label class="check saved">
      <input type="checkbox" bind:checked={saved} {disabled} />
      <span>{m.password_saved()}</span>
    </label>
  {/if}
</div>

<style>
  .pwfield {
    display: grid;
    gap: 0.45rem;
  }
  .entry {
    display: flex;
    gap: 0.5rem;
    align-items: center;
  }
  .entry input {
    flex: 1;
    min-width: 0;
  }
  .entry {
    position: relative;
  }
  .entry input {
    padding-right: 6.5rem;
    font-family: var(--font-mono, ui-monospace, monospace);
  }
  .icons {
    position: absolute;
    right: 0.35rem;
    top: 50%;
    transform: translateY(-50%);
    display: flex;
    gap: 0.15rem;
  }
  .icon {
    width: 2rem;
    height: 2rem;
    padding: 0.35rem;
    border: 0;
    border-radius: 8px;
    background: transparent;
    color: var(--text-muted);
    cursor: pointer;
  }
  .icon:hover:not(:disabled) {
    background: var(--surface-3);
    color: var(--text);
  }
  .icon svg {
    width: 100%;
    height: 100%;
    fill: none;
    stroke: currentColor;
    stroke-width: 2;
    stroke-linecap: round;
    stroke-linejoin: round;
  }
  .meter {
    height: 6px;
    border-radius: 999px;
    background: var(--surface-3);
    overflow: hidden;
  }
  .meter span {
    display: block;
    height: 100%;
    transition: width 0.15s;
    background: var(--bad-fg);
  }
  .meter .s2 {
    background: var(--warn-fg);
  }
  .meter .s3,
  .meter .s4 {
    background: var(--ok-fg);
  }
  .hint {
    margin: 0;
    font-size: 0.8rem;
    color: var(--text-muted);
  }
  .rules {
    list-style: none;
    margin: 0;
    padding: 0;
    font-size: 0.85rem;
    color: var(--text-muted);
  }
  .rules li::before {
    content: '○ ';
  }
  .rules li.met {
    color: var(--ok-fg);
  }
  .rules li.met::before {
    content: '✓ ';
  }
  .saved {
    background: var(--warn-bg);
    color: var(--warn-fg);
    border-radius: 10px;
    padding: 0.55rem 0.75rem;
  }
</style>
