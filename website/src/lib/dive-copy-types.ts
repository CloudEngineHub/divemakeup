export type Item = { t: string; d: string };

export interface DiveCopy {
  hero: {
    title: string;
    titleAccent: string;
    sub: string;
    download: string;
    github: string;
    meta: string;
  };
  demo: {
    title: string;
    note: string;
    replay: string;
    idle: string;
    listening: string;
    thinking: string;
    step: string; // "{n}" is replaced by the step number
    done: string;
    confirmTitle: string;
    confirmAllow: string;
    confirmDeny: string;
    denied: string;
    photo: { app: string; export: string; save: string };
    sheet: { app: string; item: string; spent: string; limit: string; rows: [string, string, string] };
    files: { app: string; prefix: string };
    scenarios: [Scenario, Scenario, Scenario];
  };
  depth: {
    surface: string;
    map: string;
    ways: string;
    island: string;
    safety: string;
    models: string;
    privacy: string;
    extend: string;
    download: string;
  };
  map: { title: string; sub: string; groups: { name: string; items: Item[] }[] };
  ways: { title: string; sub: string; doTitle: string; doBody: string; showTitle: string; showBody: string };
  island: { title: string; sub: string; states: [Item, Item, Item, Item, Item] };
  safety: {
    title: string;
    sub: string;
    modes: [string, string, string, string];
    modeDesc: [string, string, string, string];
    actions: [string, string, string, string];
    go: string;
    ask: string;
    no: string;
    floor: string;
  };
  models: { title: string; sub: string; points: Item[] };
  privacy: { title: string; sub: string; points: Item[] };
  extend: { title: string; sub: string; skills: Item; skillsLink: string; mcp: Item; replay: Item };
}

export type Scenario = { chip: string; said: string; steps: [string, string, string]; result: string };
