import { toast } from "./Toasts";

export async function copyText(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    toast(
      "Copy failed: the browser refused clipboard access. Select the text and copy it yourself.",
      "error",
    );
    return false;
  }
}
