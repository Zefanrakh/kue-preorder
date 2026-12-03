// Compile-only check of the photo upload as the CMS (C2, C3) will use it: a
// photo already shrunk in the browser goes up as bytes, and the path comes
// back for image_path or proof_path. Field errors (content, purpose) go
// under the photo; ResourceExhausted asks for a smaller photo; Unavailable
// means "coba lagi sebentar lagi". Nothing here executes.
import { Code, ConnectError, createClient } from "@connectrpc/connect";
import { createConnectTransport } from "@connectrpc/connect-web";

import { ImagePurpose, MediaService } from "../gen/ts/kuepreorder/media/v1/media_pb";
import { FieldErrorsSchema } from "../gen/ts/kuepreorder/validation/v1/validation_pb";

// The binary format sends the bytes as they are; JSON, the default, would
// send them as base64, a third larger. The server takes either.
const media = createClient(MediaService, createConnectTransport({ baseUrl: "http://localhost:8080", useBinaryFormat: true }));

const auth = (accessToken: string) => ({ headers: { Authorization: `Bearer ${accessToken}` } });

type Uploaded = { kind: "done"; path: string } | { kind: "fix"; fields: Record<string, string> } | { kind: "too_big" } | { kind: "later" };

export async function uploadPhoto(accessToken: string, photo: Blob, purpose: ImagePurpose.PRODUCT_PHOTO | ImagePurpose.PAYMENT_PROOF): Promise<Uploaded> {
  const content = new Uint8Array(await photo.arrayBuffer());
  try {
    const res = await media.uploadImage({ purpose, content }, auth(accessToken));
    return { kind: "done", path: res.path };
  } catch (err) {
    const cerr = ConnectError.from(err);
    if (cerr.code === Code.InvalidArgument) {
      return { kind: "fix", fields: cerr.findDetails(FieldErrorsSchema)[0]?.fields ?? {} };
    }
    // ResourceExhausted: the message was over the size limit, shrink it.
    // Unavailable: Storage is down, or the server is busy; try again.
    if (cerr.code === Code.ResourceExhausted) {
      return { kind: "too_big" };
    }
    if (cerr.code === Code.Unavailable) {
      return { kind: "later" };
    }
    throw cerr;
  }
}

// A product photo is public: the storefront shows it from Storage directly.
export function productPhotoURL(supabaseURL: string, imagePath: string): string | undefined {
  return imagePath === "" ? undefined : `${supabaseURL}/storage/v1/object/public/products/${imagePath}`;
}
