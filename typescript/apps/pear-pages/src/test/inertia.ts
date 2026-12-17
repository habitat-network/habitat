import { useForm, usePage } from "@inertiajs/react";
import { vi } from "vitest";

// mockInertia makes the mocked useForm and usePage (see vi.mock in each
// test) behave as they would on a page the server just rendered with errors:
// the form holds data, isn't processing, and the page's errors prop is set.
export function mockInertia(errors: Record<string, string> = {}) {
  vi.mocked(usePage).mockReturnValue({
    props: { errors },
  } as unknown as ReturnType<typeof usePage>);
  vi.mocked(useForm).mockImplementation(((data: Record<string, unknown>) => ({
    data,
    setData: vi.fn(),
    transform: vi.fn(),
    post: vi.fn(),
    processing: false,
    errors,
  })) as unknown as typeof useForm);
}
