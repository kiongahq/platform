/** A rectangle in graph coordinates. */
export type GraphRect = { x: number; y: number; width: number; height: number };

/**
 * Keeps a dragged node fully inside the visible area, so it can't be clipped out of
 * view when the pointer leaves the canvas. A node wider than the area stays at its
 * left or top edge, and the graph's origin always wins.
 */
export function clampToVisible(
  position: { x: number; y: number },
  size: { width: number; height: number },
  visible: GraphRect,
): { x: number; y: number } {
  const clamp = (value: number, start: number, room: number, length: number) =>
    Math.max(0, start, Math.min(value, start + Math.max(0, room - length)));
  return {
    x: clamp(position.x, visible.x, visible.width, size.width),
    y: clamp(position.y, visible.y, visible.height, size.height),
  };
}

/**
 * Finds room for a new card inside the visible area: on the 20 unit grid, clear of
 * everything in `taken`, and as close to the middle as possible. Returns undefined
 * when the area has no such room.
 */
export function freePosition(
  visible: GraphRect,
  size: { width: number; height: number },
  taken: GraphRect[],
  gap = 20,
): { x: number; y: number } | undefined {
  const grid = 20;
  const first = (start: number) => Math.max(0, Math.ceil(start / grid) * grid);
  const middle = {
    x: visible.x + (visible.width - size.width) / 2,
    y: visible.y + (visible.height - size.height) / 2,
  };
  let best: { x: number; y: number } | undefined,
    distance = Infinity;
  for (let y = first(visible.y); y + size.height <= visible.y + visible.height; y += grid)
    for (let x = first(visible.x); x + size.width <= visible.x + visible.width; x += grid) {
      const away = Math.hypot(x - middle.x, y - middle.y);
      if (away >= distance) continue;
      const clear = taken.every(
        (other) =>
          x >= other.x + other.width + gap ||
          other.x >= x + size.width + gap ||
          y >= other.y + other.height + gap ||
          other.y >= y + size.height + gap,
      );
      if (clear) {
        best = { x, y };
        distance = away;
      }
    }
  return best;
}
