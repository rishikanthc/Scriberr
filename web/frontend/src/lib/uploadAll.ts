/**
 * Upload items one at a time and report what happened to each.
 *
 * Callers get the failure count back so they can decide what to do with the
 * source data. The audio recorder keeps an unsaved recording when this
 * reports a failure; it used to discard it because failures were swallowed.
 */
export async function uploadAll<T>(
	items: T[],
	upload: (item: T) => Promise<unknown>,
	onResult?: (index: number, error?: unknown) => void,
): Promise<{ succeeded: number; failed: number }> {
	let succeeded = 0;
	let failed = 0;
	for (let i = 0; i < items.length; i++) {
		try {
			await upload(items[i]);
			succeeded++;
			onResult?.(i);
		} catch (error) {
			failed++;
			onResult?.(i, error);
		}
	}
	return { succeeded, failed };
}
