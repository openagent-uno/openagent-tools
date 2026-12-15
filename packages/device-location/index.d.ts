export type DeviceLocation = {
  latitude:number; longitude:number; accuracy:number; capturedAt:number;
};
export const locationTool: {name:'get_current_location'; description:string; inputSchema:Record<string,unknown>};
export function validLocation(value:unknown): value is DeviceLocation;
export function normalizeLocation(value:unknown): DeviceLocation | undefined;
export function deviceLocation(args:unknown, store:{read():Promise<unknown>}): Promise<
  ({status:'available'} & DeviceLocation) | {status:'not_shared'; message:string}
>;
export type LocationRequest = { requestId:string; expiresAt:number };
export class LocationRequests {
  constructor(waitMs?:number);
  request(key:readonly string[]):Promise<DeviceLocation|null>;
  pending(key:readonly string[]):LocationRequest|null;
  respond(key:readonly string[],requestId:string,position:unknown):boolean;
  cancel(key:readonly string[]):void;
}
