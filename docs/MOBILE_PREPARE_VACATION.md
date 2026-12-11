# Prompt pentru aplicația mobilă: „Pregătește casa” și modul de vacanță

Textul de sub linie e scris ca să fie lipit întreg în Gemini (Antigravity), cu proiectul `SmarHomeApp` deschis. Partea de hub e gata în repo-ul `SmartHome` și trebuie instalată pe Pi înainte de proba pe telefon. Rutele sunt descrise în [API_CONTRACT.md](./API_CONTRACT.md) §3.13.

---

Ești programator pe aplicația Expo / React Native din folderul `mobile/` (Expo 58, React Native 0.88, expo-router, TypeScript strict, `lucide-react-native`, font Manrope). Citește întâi `AGENTS.md`. Rutele expo-router sunt în `mobile/app/`, restul codului în `mobile/src/`. Interfața e în engleză și rămâne așa.

Adaugă două funcții. Hub-ul de pe Raspberry Pi le are deja; aplicația doar le arată și trimite comenzi.

1. **Butoane care pregătesc casa înainte să ajungem.** Familia își face butoanele ei: nume, iconiță, ce aparate pornesc și cum. Le poate edita și șterge. Un buton pornește pe loc sau la timp pentru o oră de sosire.
2. **Vacanță, cu mai multe moduri.** Fiecare mod spune sub ce temperatură se încălzește casa și peste ce temperatură se răcește. Iarna țevile nu îngheață, vara plantele nu se ofilesc. Modurile se pot edita, adăuga și șterge.

## Cum merge (nu schimba aceste reguli)

- **Hub-ul face totul, nu telefonul.** Telefonul ajunge la hub doar prin Wi-Fi-ul casei; nu există cloud. De aceea ora sosirii se setează înainte de plecare, iar hub-ul pornește singur butonul, și cu telefonul închis sau plecat. Nu pune în aplicație temporizatoare care trimit comenzi mai târziu.
- `lead_min` e timpul de care are nevoie casa: un buton cu `lead_min: 45`, pentru sosirea la 18:30, pornește la 17:45.
- Când un buton pornește în timpul unei vacanțe, hub-ul încheie întâi vacanța. Așa se face întoarcerea: la pornirea vacanței alegi un buton și o oră.
- La pornirea unei vacanțe hub-ul stinge luminile și anulează programările vechi. Dacă modul are `arm: true`, armează alarma. La sfârșit pune la loc încălzirea, aerul condiționat și ventilația, dar nu dezarmează: pentru asta e nevoie de PIN sau de tag, ca până acum.
- Cât ține vacanța, hub-ul refuză comenzile manuale pentru încălzire, aer condiționat și ventilație (409, cu un mesaj clar). Luminile rămân libere.
- În timpul unei alarme de gaz sau de incendiu hub-ul pune vacanța pe pauză (`doing: "paused"`) și refuză, cu un mesaj clar, butoanele, pornirea și încheierea vacanței.
- **Nimic din ce adaugi nu sună și nu vibrează.** Fără sunete, vibrații sau notificări noi.
- Rutele noi nu cer PIN.

## Pasul 1: tipurile

În `src/types/hub.ts`, înainte de `export interface HubState`, adaugă:

```ts
/** A setting of one appliance inside a scene. `on` is always sent. */
export interface SceneAction extends AppliancePatch {
  id: string;
  on: boolean;
}

/** When a scene is planned: the hub starts it at `start_at`, ready for `arrive_at`. */
export interface ScenePlan {
  arrive_at: string;
  start_at: string;
}

/** A button that prepares the house. */
export interface Scene {
  id: string;
  name: string;
  icon: string;
  /** Shown on the Home tab too. */
  pinned: boolean;
  /** Starts this many minutes before the arrival (0-180). */
  lead_min: number;
  actions: SceneAction[];
  planned: ScenePlan | null;
}

export type SceneDraft = Omit<Scene, 'id' | 'planned'>;

export interface VacationMode {
  id: string;
  name: string;
  icon: string;
  /** Heat below this, 5-25 °C. null = the heating stays off. */
  min_temp: number | null;
  /** Cool above this, 18-31 °C. null = no cooling. */
  max_temp: number | null;
  /** Arm the alarm when the vacation starts. */
  arm: boolean;
}

export type VacationModeDraft = Omit<VacationMode, 'id'>;

export interface VacationNow {
  mode: string;
  name: string;
  since: string;
  doing: 'heating' | 'cooling' | 'ventilating' | 'holding' | 'paused';
  /** One sentence from the hub, ready to show. */
  msg: string;
  outside: number | null;
}

export interface VacationState {
  modes: VacationMode[];
  active: VacationNow | null;
}
```

În `HubState`, după `home?: string;`, adaugă:

```ts
  /** null or missing: this hub is older and has no buttons or vacation modes. */
  scenes?: Scene[] | null;
  vacation?: VacationState | null;
```

Ambele vin cu starea live (`state` din `useHub()`), deci ecranele se actualizează singure după fiecare comandă. Exemplu:

```json
{
  "scenes": [
    {
      "id": "warm-home", "name": "Warm home", "icon": "flame", "pinned": true, "lead_min": 45,
      "actions": [
        { "id": "heater-bedroom", "on": true, "target": 22 },
        { "id": "light-living", "on": true, "level": 60 }
      ],
      "planned": { "arrive_at": "2026-12-14T16:30:00Z", "start_at": "2026-12-14T15:45:00Z" }
    }
  ],
  "vacation": {
    "modes": [
      { "id": "winter", "name": "Winter", "icon": "snowflake", "min_temp": 13, "max_temp": null, "arm": true }
    ],
    "active": {
      "mode": "winter", "name": "Winter", "since": "2026-12-11T07:11:40Z", "doing": "holding",
      "msg": "The heating starts below 13 °C: 22.5 °C inside, -2 °C outside", "outside": -2
    }
  }
}
```

## Pasul 2: rutele

Creează `src/services/smarthome/housePresets.ts` exact așa. E testat cu programul hub-ului, pornit cu senzori simulați, prin canalul criptat:

```ts
import type {
  Appliance,
  AppliancePatch,
  Scene,
  SceneAction,
  SceneDraft,
  ScenePlan,
  VacationMode,
  VacationModeDraft,
} from '../../types/hub';

// The hub's limits (internal/hub/presets.go). It refuses anything else.
export const NAME_MAX = 24;
export const LEAD_MAX_MIN = 180;
export const LEAD_STEP_MIN = 5;
export const MIN_TEMP = { lowest: 5, highest: 25, start: 13 };
export const MAX_TEMP = { lowest: 18, highest: 31, start: 28 };
export const TEMP_GAP = 3;
export const TARGET_RANGE = { ac: [16, 30], heater: [5, 30] } as const;

/** The icon names the app offers. The hub keeps any name; unknown ones show as `home`. */
export const PRESET_ICONS = [
  'home',
  'flame',
  'snowflake',
  'sun',
  'moon',
  'lightbulb',
  'fan',
  'leaf',
  'luggage',
  'plane',
] as const;
export type PresetIcon = (typeof PRESET_ICONS)[number];

export function presetIcon(name: string): PresetIcon {
  return (PRESET_ICONS as readonly string[]).includes(name) ? (name as PresetIcon) : 'home';
}

type Ok = { ok: boolean };
type Saved = { ok: boolean; id: string };

/** Every route of the buttons and the vacation modes, over either hub client. */
export function houseCommands(post: <T>(path: string, body: unknown) => Promise<T>) {
  const at = (root: string, id: string, verb?: string) =>
    `${root}/${encodeURIComponent(id)}${verb ? `/${verb}` : ''}`;
  const scenes = '/api/scenes';
  const modes = '/api/vacation/modes';
  return {
    createScene: (draft: SceneDraft) => post<Saved>(scenes, draft),
    updateScene: (id: string, draft: SceneDraft) => post<Saved>(at(scenes, id), draft),
    deleteScene: (id: string) => post<Ok>(at(scenes, id, 'delete'), {}),
    startSceneNow: (id: string) => post<Ok>(at(scenes, id, 'run'), {}),
    /** The hub starts the scene `lead_min` before the arrival, also with the phone away. */
    planScene: (id: string, minutesUntilArrival: number) =>
      post<Ok>(at(scenes, id, 'run'), { in_min: minutesUntilArrival }),
    cancelPlan: (id: string) => post<Ok>(at(scenes, id, 'cancel'), {}),

    createMode: (draft: VacationModeDraft) => post<Saved>(modes, draft),
    updateMode: (id: string, draft: VacationModeDraft) => post<Saved>(at(modes, id), draft),
    deleteMode: (id: string) => post<Ok>(at(modes, id, 'delete'), {}),
    /** `back`: the scene that gets the house ready for the return, and ends the vacation. */
    startVacation: (modeId: string, back?: { sceneId: string; minutesUntilReturn: number }) =>
      post<Ok>(
        '/api/vacation/start',
        back
          ? { mode: modeId, scene: back.sceneId, back_in_min: back.minutesUntilReturn }
          : { mode: modeId }
      ),
    endVacation: () => post<Ok>('/api/vacation/end', {}),
  };
}
export type HouseCommands = ReturnType<typeof houseCommands>;

/**
 * Minutes from now until `when`, at least 1. The hub gets a duration, not a date,
 * so a phone and a Pi whose clocks differ still agree.
 */
export function minutesUntil(when: Date, now = Date.now()): number {
  return Math.max(1, Math.round((when.getTime() - now) / 60_000));
}

/** "18:30" today, "Tomorrow 18:30", otherwise "Sat 20 Dec 18:30". */
export function formatWhen(iso: string, now = new Date()): string {
  const t = new Date(iso);
  const two = (n: number) => String(n).padStart(2, '0');
  const clock = `${two(t.getHours())}:${two(t.getMinutes())}`;
  const day = (d: Date) => new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime();
  const days = Math.round((day(t) - day(now)) / 86_400_000);
  if (days === 0) return clock;
  if (days === 1) return `Tomorrow ${clock}`;
  const week = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];
  const months = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
  return `${week[t.getDay()]} ${t.getDate()} ${months[t.getMonth()]} ${clock}`;
}

/** "Ready at 18:30 · starts at 17:45". */
export function planText(plan: ScenePlan, now = new Date()): string {
  return `Ready at ${formatWhen(plan.arrive_at, now)} · starts at ${formatWhen(plan.start_at, now)}`;
}

/** "Heating 22 °C · Living room lights 60%". */
export function sceneSummary(scene: Pick<Scene, 'actions'>, appliances: Appliance[]): string {
  return scene.actions
    .map((a) => {
      const it = appliances.find((x) => x.id === a.id);
      const name = it?.name ?? a.id;
      if (!a.on) return `${name} off`;
      if (it?.kind === 'fan') return a.level ? `${name} speed ${a.level}` : `${name} on`;
      if (a.target != null) return `${name} ${a.target} °C`;
      return a.level != null ? `${name} ${a.level}%` : `${name} on`;
    })
    .join(' · ');
}

/** "Heats below 13 °C · Cools above 28 °C · Arms the alarm". */
export function modeSummary(mode: VacationModeDraft): string {
  return [
    mode.min_temp != null ? `Heats below ${mode.min_temp} °C` : 'No heating',
    mode.max_temp != null ? `Cools above ${mode.max_temp} °C` : 'No cooling',
    ...(mode.arm ? ['Arms the alarm'] : []),
  ].join(' · ');
}

/** What the editor puts in a scene when an appliance is added to it: its settings of now, switched on. */
export function actionFrom(x: Appliance): SceneAction {
  const patch: AppliancePatch =
    x.kind === 'light'
      ? { level: x.level > 0 ? x.level : 80 }
      : x.kind === 'fan'
      ? { level: Math.min(3, Math.max(1, x.level)) }
      : x.kind === 'ac'
      ? { target: x.target ?? 24, mode: (x.mode as AppliancePatch['mode']) ?? 'cool' }
      : { target: x.target ?? 21 };
  return { id: x.id, on: true, ...patch };
}

const nameError = (name: string) => {
  const n = [...name.trim()].length;
  return n < 1 || n > NAME_MAX ? `The name must have 1-${NAME_MAX} characters` : null;
};

/** The first thing the hub would refuse, or null. */
export function sceneError(d: SceneDraft): string | null {
  return nameError(d.name) ?? (d.actions.length === 0 ? 'Choose at least one appliance' : null);
}

export function modeError(d: VacationModeDraft): string | null {
  const tooClose = d.min_temp != null && d.max_temp != null && d.max_temp - d.min_temp < TEMP_GAP;
  return (
    nameError(d.name) ??
    (tooClose ? `Leave at least ${TEMP_GAP} °C between heating and cooling` : null)
  );
}

export const sceneDraft = ({ name, icon, pinned, lead_min, actions }: Scene): SceneDraft => ({
  name,
  icon,
  pinned,
  lead_min,
  actions,
});

export const modeDraft = ({ name, icon, min_temp, max_temp, arm }: VacationMode): VacationModeDraft => ({
  name,
  icon,
  min_temp,
  max_temp,
  arm,
});
```

Leagă-l în interfața `HubClient` și în cei doi clienți, fără să schimbi altceva în ei:

```diff
# src/services/smarthome/EncryptedHubClient.ts
@@
 } from './hubClient';
+import { houseCommands } from './housePresets';
 import { BAD_HUB_REPLY_MESSAGE } from './pairing';
@@
   readonly encrypted = true;
+  readonly house = houseCommands((path, body) => this.callJson('POST', path, body));
   private readonly secure: SecureHubClient;
# src/services/smarthome/SmartHomeHubClient.ts
@@
 } from './hubClient';
+import { houseCommands } from './housePresets';
 import {
@@
   readonly encrypted = false;
+  readonly house = houseCommands((path, body) => this.requestJSON('POST', path, { body }));
   private token: string;
# src/services/smarthome/hubClient.ts
@@
 } from '../../types/hub';
+import type { HouseCommands } from './housePresets';
 import type { StreamDecoder } from './secureChannel';
@@
 
+  // Buttons that prepare the house, and vacation modes
+  readonly house: HouseCommands;
+
   // Users (RFID residents) POST commands
```

În ecrane, comenzile sunt `client.house.startSceneNow(id)`, `client.house.startVacation(id)` și așa mai departe. O eroare a hub-ului ajunge ca `ApiError`, cu un `message` bun de arătat omului.

## Pasul 3: testele

Adaugă `"src/services/smarthome/housePresets.ts"` în lista `include` din `tsconfig.test.json` și creează `tests/housePresets.test.ts`:

```ts
import './_testEnv';

import assert from 'node:assert/strict';
import test from 'node:test';

import { SmartHomeHubClient } from '../src/services/smarthome/SmartHomeHubClient';
import {
  actionFrom,
  formatWhen,
  houseCommands,
  minutesUntil,
  modeError,
  modeSummary,
  planText,
  presetIcon,
  sceneDraft,
  sceneError,
  sceneSummary,
} from '../src/services/smarthome/housePresets';
import type { Appliance, Scene, SceneDraft, VacationModeDraft } from '../src/types/hub';

const appliance = (over: Partial<Appliance>): Appliance => ({
  id: 'x',
  name: 'X',
  kind: 'light',
  room: 'Room',
  on: false,
  level: 0,
  active: false,
  watts: 0,
  ...over,
});

const APPLIANCES: Appliance[] = [
  appliance({ id: 'light-living', name: 'Living room lights', level: 80 }),
  appliance({ id: 'ac-living', name: 'Air conditioning', kind: 'ac', target: 22, mode: 'cool' }),
  appliance({ id: 'heater-bedroom', name: 'Heating', kind: 'heater', target: 21 }),
  appliance({ id: 'fan-kitchen', name: 'Ventilation', kind: 'fan', level: 1 }),
];

const SCENE: Scene = {
  id: 'warm-home',
  name: 'Warm home',
  icon: 'flame',
  pinned: true,
  lead_min: 45,
  actions: [
    { id: 'heater-bedroom', on: true, target: 22 },
    { id: 'light-living', on: true, level: 60 },
    { id: 'fan-kitchen', on: false },
  ],
  planned: null,
};

const MODE: VacationModeDraft = { name: 'Winter', icon: 'snowflake', min_temp: 13, max_temp: null, arm: true };

test('every command posts to its own route with the body the hub expects', async () => {
  const sent: [string, unknown][] = [];
  const house = houseCommands(async <T>(path: string, body: unknown) => {
    sent.push([path, body]);
    return { ok: true, id: 'n1' } as T;
  });
  const draft = sceneDraft(SCENE);
  await house.createScene(draft);
  await house.updateScene('a/b', draft);
  await house.startSceneNow('warm-home');
  await house.planScene('warm-home', 90);
  await house.cancelPlan('warm-home');
  await house.deleteScene('warm-home');
  await house.createMode(MODE);
  await house.updateMode('winter', MODE);
  await house.deleteMode('winter');
  await house.startVacation('winter');
  await house.startVacation('winter', { sceneId: 'warm-home', minutesUntilReturn: 2880 });
  await house.endVacation();
  assert.deepEqual(sent, [
    ['/api/scenes', draft],
    ['/api/scenes/a%2Fb', draft],
    ['/api/scenes/warm-home/run', {}],
    ['/api/scenes/warm-home/run', { in_min: 90 }],
    ['/api/scenes/warm-home/cancel', {}],
    ['/api/scenes/warm-home/delete', {}],
    ['/api/vacation/modes', MODE],
    ['/api/vacation/modes/winter', MODE],
    ['/api/vacation/modes/winter/delete', {}],
    ['/api/vacation/start', { mode: 'winter' }],
    ['/api/vacation/start', { mode: 'winter', scene: 'warm-home', back_in_min: 2880 }],
    ['/api/vacation/end', {}],
  ]);
  assert.ok(!('id' in draft) && !('planned' in draft));
});

test('the hub clients carry the commands, and a refusal keeps the hub message', async () => {
  const real = globalThis.fetch;
  globalThis.fetch = (async () =>
    new Response('{"error":{"code":"conflict","message":"not during the gas alarm"}}', { status: 409 })) as typeof fetch;
  try {
    const client = new SmartHomeHubClient({ baseUrl: 'http://192.168.0.103:8080', token: 't' });
    await assert.rejects(client.house.startSceneNow('warm-home'), /not during the gas alarm/);
  } finally {
    globalThis.fetch = real;
  }
});

test('the hub gets a duration of at least one minute', () => {
  const now = Date.UTC(2026, 11, 11, 10, 0, 0);
  assert.equal(minutesUntil(new Date(now + 90 * 60_000), now), 90);
  assert.equal(minutesUntil(new Date(now + 10_000), now), 1);
  assert.equal(minutesUntil(new Date(now - 60_000), now), 1);
});

test('times are short and say the day when it is not today', () => {
  const now = new Date(2026, 11, 11, 10, 0);
  assert.equal(formatWhen(new Date(2026, 11, 11, 18, 30).toISOString(), now), '18:30');
  assert.equal(formatWhen(new Date(2026, 11, 12, 8, 5).toISOString(), now), 'Tomorrow 08:05');
  assert.equal(formatWhen(new Date(2026, 11, 20, 18, 0).toISOString(), now), 'Sun 20 Dec 18:00');
  assert.equal(
    planText(
      { arrive_at: new Date(2026, 11, 11, 18, 30).toISOString(), start_at: new Date(2026, 11, 11, 17, 45).toISOString() },
      now
    ),
    'Ready at 18:30 · starts at 17:45'
  );
});

test('summaries read as a person would say them', () => {
  assert.equal(sceneSummary(SCENE, APPLIANCES), 'Heating 22 °C · Living room lights 60% · Ventilation off');
  assert.equal(modeSummary(MODE), 'Heats below 13 °C · No cooling · Arms the alarm');
  assert.equal(presetIcon('flame'), 'flame');
  assert.equal(presetIcon('something-newer'), 'home');
});

test('an appliance joins a scene switched on, with settings the hub accepts', () => {
  assert.deepEqual(APPLIANCES.map(actionFrom), [
    { id: 'light-living', on: true, level: 80 },
    { id: 'ac-living', on: true, target: 22, mode: 'cool' },
    { id: 'heater-bedroom', on: true, target: 21 },
    { id: 'fan-kitchen', on: true, level: 1 },
  ]);
  assert.equal(actionFrom(appliance({ level: 0 })).level, 80);
});

test('the editors say what the hub would refuse', () => {
  const draft: SceneDraft = sceneDraft(SCENE);
  assert.equal(sceneError(draft), null);
  assert.match(sceneError({ ...draft, name: '  ' }) ?? '', /1-24/);
  assert.match(sceneError({ ...draft, name: 'x'.repeat(25) }) ?? '', /1-24/);
  assert.match(sceneError({ ...draft, actions: [] }) ?? '', /at least one/);
  assert.equal(modeError(MODE), null);
  assert.match(modeError({ ...MODE, min_temp: 20, max_temp: 22 }) ?? '', /3 °C/);
});
```

Rulează `npm run mobile:test` din rădăcina repo-ului. Trebuie să treacă toate: cele 24 de acum și aceste 7. Abia apoi treci la ecrane.

## Pasul 4: componente noi, în `src/components/glassy/`

Folosește ce există: `GlassCard`, `StatusPill`, `GlassBackdrop`, culorile `DARK_GLASSY` / `LIGHT_GLASSY`, `getTonePalette` și `FONTS`. Butoanele, chip-urile și pașii −/+ arată ca în `app/(tabs)/devices.tsx` și `app/(tabs)/index.tsx`. Nu adăuga pachete npm.

1. **`PresetIcon.tsx`**: `({ name, size, color })`. Duce `presetIcon(name)` la iconița lucide: `home → Home`, `flame → Flame`, `snowflake → Snowflake`, `sun → Sun`, `moon → Moon`, `lightbulb → Lightbulb`, `fan → Fan`, `leaf → Leaf`, `luggage → Luggage`, `plane → Plane`.
2. **`WhenPicker.tsx`**: `({ value: Date, onChange, quick, isDark })`. Sus, chip-uri rapide primite prin `quick` (de exemplu `30 min`, `1 h`, `2 h`, `4 h`). Sub ele, trei rânduri cu −/+: ziua, ora și minutele (din 5 în 5). Valoarea se arată mare, cu `formatWhen`. Nu lasă o oră din trecut și nici mai mult de 180 de zile.
3. **`SceneEditorModal.tsx`**: nume (`TextInput`, cel mult `NAME_MAX` caractere), iconiță (un rând de chip-uri din `PRESET_ICONS`), `Start … min before arrival` (pași de `LEAD_STEP_MIN`, între 0 și `LEAD_MAX_MIN`), comutatorul `Show on Home` (`pinned`) și lista din `state.appliances`. Fiecare aparat are un comutator `Include`. Când îl incluzi, intră cu `actionFrom(aparat)` și apar reglajele lui:
   - toate: pornit sau oprit (`on`);
   - lumină: `level` 10–100 %, din 10 în 10;
   - ventilație: `level` 1, 2 sau 3;
   - încălzire și aer condiționat: `target` din 0,5 în 0,5 °C, în limitele din `TARGET_RANGE`; aerul condiționat are și `mode` (`cool`, `dry`, `fan`).
4. **`StartSceneModal.tsx`**: numele, `sceneSummary(...)`, butonul `Start now`, apoi `I arrive at` cu `WhenPicker` și butonul `Plan it`, care cheamă `planScene(id, minutesUntil(when))`. Sub oră, scrie când pornește: ora sosirii minus `lead_min`, dar nu în trecut. Dacă e o vacanță activă, arată `This ends the vacation.`
5. **`VacationModeEditorModal.tsx`**: nume, iconiță, `Heat below` (comutator și pași de 0,5 °C, limite `MIN_TEMP`, pornește de la `MIN_TEMP.start`), `Cool above` (la fel, cu `MAX_TEMP`), `Arm the alarm when it starts`. Un comutator oprit trimite `null`.
6. **`StartVacationModal.tsx`**: numele modului, `modeSummary(mode)`, comutatorul `Get the house ready for our return`. Când e pornit: alegi un buton din `state.scenes` și ora întoarcerii (`WhenPicker`, cu chip-urile `Tomorrow`, `3 days`, `1 week`, `2 weeks`). Butonul `Start vacation` cheamă `startVacation(mode.id, back)`.

Reguli pentru toate ferestrele:

- Folosește `Modal` din React Native, ca în `HomeSwitcherModal.tsx`, cu conținutul într-un `ScrollView` cu `keyboardShouldPersistTaps="handled"`. Cel mult un `Modal` deschis odată.
- Starea live se schimbă de câteva ori pe secundă. Copiază butonul sau modul într-o stare locală o singură dată, la deschidere; nu o reseta la fiecare `state` nou, altfel se pierde ce scrie omul. Cel mai simplu: montează fereastra doar cât e deschisă (`{editing ? <SceneEditorModal … /> : null}`) și pornește de la `useState(() => …)`, fără `useEffect`.
- `actions.toast` e acoperit de un `Modal` deschis. Cheamă comanda într-un `try/catch`, închide fereastra doar dacă a reușit, iar altfel scrie `err.message` în fereastră. Cât așteaptă răspunsul, butonul e dezactivat.
- Înainte de salvare folosește `sceneError(draft)` și `modeError(draft)`. La editare trimite tot obiectul (`sceneDraft`, `modeDraft`), nu doar ce s-a schimbat.

## Pasul 5: ecranele

1. **`app/prepare.tsx`** („Get the house ready”) și **`app/vacation.tsx`** („Vacation”), cu antetul și butonul înapoi ca în `app/users.tsx`. Adaugă-le în `app/_layout.tsx`, în grupul `guard={authenticated}`, lângă `users`.
   - **Prepare**: câte un `GlassCard` pentru fiecare buton, cu iconița, numele, `sceneSummary` și `Starts … min before you arrive`. Dacă are `planned`, arată `planText(planned)` și butonul `Cancel plan`. Acțiuni: `Start` (deschide `StartSceneModal`), `Edit`, `Delete`. Jos, `New button`. Sub titlu: `Set the time before you leave. The hub runs it on its own, even while your phone is away.`
   - **Vacation**: dacă `vacation.active` există, sus e un card cu numele, `msg` (exact textul hub-ului), `StatusPill` cu `doing`, întoarcerea (butonul din `state.scenes` care are `planned`, cu `planText`; dacă sunt mai multe, cel care pornește primul) și `End vacation`. Sub el, câte un card pentru fiecare mod: iconiță, nume, `modeSummary`, `Start` (sau `Switch to this` în timpul unei vacanțe), `Edit`, `Delete`. Jos, `New mode`.
2. **Ecranul Home** (`app/(tabs)/index.tsx`), imediat după cardurile ușii și al alarmei:
   - dacă e vacanță, un card cu `Vacation · <name>`, `msg` și `Details`, care duce la `/vacation`;
   - un card `Get the house ready`, cu butoanele `pinned` ca plăcuțe pe două coloane, în stilul `applianceGrid`: iconiță, nume, iar dedesubt ora din `planned` sau `Tap to start`. O atingere deschide `StartSceneModal`. În dreapta sus, două pastile: `Edit` spre `/prepare` și `Vacation` spre `/vacation`.
3. **Ecranul Devices** (`app/(tabs)/devices.tsx`):
   - limita de jos a temperaturii vine din `TARGET_RANGE`: la încălzire e acum 5 °C, nu 16;
   - în vacanță, controalele pentru tot ce nu e lumină sunt dezactivate, cu textul `Kept by the vacation mode`.
4. Culorile stării vacanței: `heating` → `ochre`; `cooling`, `ventilating` și `holding` → `teal`; `paused` → `coral`.

Cazuri de tratat:

- `state.scenes == null` sau `state.vacation == null`: hub mai vechi. Pe Home nu arăta cardurile noi. Pe `/prepare` și `/vacation` scrie `This hub needs an update for this.`
- `phase !== 'online'`: dezactivează comenzile și scrie `Connect to your home Wi-Fi to change this. What is already planned still runs on the hub.`
- Listă goală: un text scurt și butonul de adăugare.
- `Delete`, `End vacation` și un `Start now` care încheie o vacanță cer confirmare cu `Alert.alert`.
- Modul activ nu se poate șterge: dezactivează `Delete` la el.
- Nume lungi: `numberOfLines`. Verifică tema deschisă, tema închisă și un ecran de 360 px lățime.

## Ce nu ai voie

- Să schimbi `secureChannel.ts`, împerecherea, `homesStore.ts` sau felul în care se păstrează cheile.
- Să pui tokenuri, chei sau PIN-uri în cod, în URL-uri ori în loguri.
- Să adaugi alt server, cloud, sunete, vibrații sau notificări.
- Să faci commit sau push. La sfârșit arată-mi ce fișiere ai schimbat.

## Verificare

1. `npm run mobile:test` din rădăcină: 31 de teste trec.
2. În `mobile/`: `npx tsc --noEmit` și `npx expo lint`, fără erori.
3. Pe telefon, în Wi-Fi-ul casei, cu hub-ul actualizat:
   - `Evening lights` → `Start now`: luminile se aprind și pe tabletă (ecranul Devices);
   - un buton nou cu `0 min`, programat la următoarele 5 minute: închide aplicația; butonul pornește singur;
   - `Winter` → `Start vacation`: pe Devices, încălzirea are 13 °C și nu se mai poate opri. Alarma se armează, deci ieși din raza senzorului sau dezarmează cu PIN-ul;
   - editează `Winter`, `Heat below` 25 °C: textul devine `Heating to 25 °C…`;
   - `End vacation`: încălzirea revine cum era.

Spune sincer ce ai verificat pe telefon și ce nu.
