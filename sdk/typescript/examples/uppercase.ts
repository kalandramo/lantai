import { z } from "zod";
import { defineCodeNode } from "../mod.ts";
export default defineCodeNode({
  input: z.strictObject({ text: z.string() }),
  output: z.strictObject({ text: z.string() }),
  run: (input) => ({ text: input.text.toUpperCase() }),
});
