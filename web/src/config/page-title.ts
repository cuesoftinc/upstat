export const SITE_NAME = "Upstat";

export function pageTitle(name: string) {
  return { absolute: `${name} | ${SITE_NAME}` };
}
