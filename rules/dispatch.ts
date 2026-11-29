// Every rule dispatch runs. Each file groups the rules for one part of the job.
// `dispatch rules init` writes these files, so nothing runs that isn't here.
// extras.ts and commands.ts are examples beyond today's behavior, and stacking.ts and peer-review.ts
// are behavior you turn on by importing them, so none of the four is imported.
import "./workers";
import "./trees";
import "./parents";
import "./escalations";
import "./nudges";
import "./notices";
import "./asks";
import "./merge";
