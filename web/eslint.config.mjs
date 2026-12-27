import { defineConfig, globalIgnores } from "eslint/config";
import nextVitals from "eslint-config-next/core-web-vitals";
import nextTs from "eslint-config-next/typescript";

// A rejection handler that returns a constant turns a failed read into an
// answer such as "no runs", so the view that asked cannot say the read failed.
const constant =
  ":matches(Literal, TemplateLiteral[expressions.length=0], ArrayExpression, ObjectExpression, Identifier[name='undefined'])";
const rejectionHandlers = [
  "CallExpression[callee.property.name='catch'] > .arguments:first-child",
  "CallExpression[callee.property.name='then'] > .arguments:nth-child(2)",
];
const constantBodies = [
  `${constant}.body`,
  "BlockStatement[body.length=0].body",
  `BlockStatement.body > ReturnStatement:first-child > ${constant}`,
];

const eslintConfig = defineConfig([
  ...nextVitals,
  ...nextTs,
  {
    files: ["src/lib/**/*.ts"],
    ignores: ["**/*.test.ts"],
    rules: {
      "no-restricted-syntax": [
        "error",
        ...rejectionHandlers.flatMap((handler) =>
          constantBodies.map((body) => ({
            selector: `${handler} > ${body}`,
            message:
              "This handler turns a failed read into an empty answer. Let the failure throw, as readJSON and readOptional in src/lib/api.ts do, and show it in the view.",
          })),
        ),
      ],
    },
  },
  globalIgnores([
    ".next/**",
    "out/**",
    "build/**",
    "playwright-report/**",
    "test-results/**",
    "next-env.d.ts",
  ]),
]);

export default eslintConfig;
