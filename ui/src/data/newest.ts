/** Holds what a page shows now, for a callback that outlives the render it was made in: `useState(() => newest(initial))`, set in an effect. */
export function newest<T>(initial: T) {
  let value = initial;
  return {
    get: () => value,
    set: (next: T) => {
      value = next;
    },
  };
}
