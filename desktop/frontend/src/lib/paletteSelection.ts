export interface PaletteSelectableItem {
  id: string;
}

export function reconcilePaletteSelection(
  selectedId: string | null,
  items: ReadonlyArray<PaletteSelectableItem>,
): { selectedId: string | null; disappeared: boolean } {
  if (selectedId === null) {
    return { selectedId: null, disappeared: false };
  }
  if (items.some(it => it.id === selectedId)) {
    return { selectedId, disappeared: false };
  }
  return { selectedId: null, disappeared: true };
}

export function stepPaletteSelection(
  selectedId: string | null,
  items: ReadonlyArray<PaletteSelectableItem>,
  delta: 1 | -1,
): string | null {
  if (items.length === 0) return null;
  const idx = selectedId ? items.findIndex(it => it.id === selectedId) : -1;
  if (idx === -1) {
    return delta > 0 ? items[0].id : items[items.length - 1].id;
  }
  return items[(idx + delta + items.length) % items.length].id;
}

export function resolveEnterCommand<T extends PaletteSelectableItem>(
  selectedId: string | null,
  items: ReadonlyArray<T>,
): T | null {
  if (!selectedId) return null;
  return items.find(it => it.id === selectedId) ?? null;
}
