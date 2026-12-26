import { router, useForm, usePage } from "@inertiajs/react";
import { vi } from "vitest";

// mockInertia makes the mocked useForm and usePage (see vi.mock in each
// test) behave as they would on a page the server just rendered with errors:
// the form holds data, isn't processing, and the page's errors prop is set.
export function mockInertia(errors: Record<string, string> = {}) {
  mockPage(errors);
  vi.mocked(useForm).mockImplementation(((data: Record<string, unknown>) => ({
    data,
    setData: vi.fn(),
    transform: vi.fn(),
    post: vi.fn(),
    processing: false,
    errors,
  })) as unknown as typeof useForm);
}

// mockPage makes the mocked usePage return a page the server rendered with
// errors. It is all that a page with Inertia's own Form needs mocked.
export function mockPage(errors: Record<string, string> = {}) {
  vi.mocked(usePage).mockReturnValue({
    props: { errors },
  } as unknown as ReturnType<typeof usePage>);
}

// spyPost records what Inertia's Form posts, without sending it.
export function spyPost() {
  return vi.spyOn(router, "post").mockImplementation(() => {});
}
